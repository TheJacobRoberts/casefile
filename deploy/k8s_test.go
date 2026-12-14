package deploy_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// object is the part of a Kubernetes manifest these tests look at.
type object struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name   string            `yaml:"name"`
		Labels map[string]string `yaml:"labels"`
	} `yaml:"metadata"`
	Spec struct {
		Ports []struct {
			Name     string `yaml:"name"`
			Port     int    `yaml:"port"`
			NodePort int    `yaml:"nodePort"`
		} `yaml:"ports"`
		Template podTemplate `yaml:"template"`
	} `yaml:"spec"`
}

type podTemplate struct {
	Spec struct {
		Containers []container `yaml:"containers"`
	} `yaml:"spec"`
}

type container struct {
	Name            string         `yaml:"name"`
	Image           string         `yaml:"image"`
	ImagePullPolicy string         `yaml:"imagePullPolicy"`
	StartupProbe    map[string]any `yaml:"startupProbe"`
	LivenessProbe   map[string]any `yaml:"livenessProbe"`
	ReadinessProbe  map[string]any `yaml:"readinessProbe"`
	Resources       struct {
		Requests map[string]string `yaml:"requests"`
		Limits   map[string]string `yaml:"limits"`
	} `yaml:"resources"`
}

func loadBase(t *testing.T) []object {
	t.Helper()
	files, err := filepath.Glob("k8s/base/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no manifests in k8s/base: %v", err)
	}
	var out []object
	for _, f := range files {
		if filepath.Base(f) == "kustomization.yaml" {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		for {
			var o object
			if err := dec.Decode(&o); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			if o.Kind != "" {
				out = append(out, o)
			}
		}
	}
	return out
}

func workloads(objs []object) []object {
	var out []object
	for _, o := range objs {
		if o.Kind == "Deployment" || o.Kind == "StatefulSet" {
			out = append(out, o)
		}
	}
	return out
}

// Every long-running workload needs all three probes, so a slow start is not
// killed (startup), a hung process is restarted (liveness) and traffic only
// reaches a ready pod (readiness), plus resource bounds for a laptop.
func TestEveryWorkloadHasProbesAndResources(t *testing.T) {
	ws := workloads(loadBase(t))
	if len(ws) < 10 {
		t.Fatalf("found only %d workloads; the manifests moved?", len(ws))
	}
	for _, w := range ws {
		for _, c := range w.Spec.Template.Spec.Containers {
			id := w.Kind + "/" + w.Metadata.Name + "/" + c.Name
			if c.ReadinessProbe == nil || c.LivenessProbe == nil || c.StartupProbe == nil {
				t.Errorf("%s: needs readiness, liveness and startup probes (got %v %v %v)", id, c.ReadinessProbe != nil, c.LivenessProbe != nil, c.StartupProbe != nil)
			}
			if c.Resources.Requests["memory"] == "" || c.Resources.Limits["memory"] == "" || c.Resources.Requests["cpu"] == "" {
				t.Errorf("%s: needs cpu and memory requests and a memory limit", id)
			}
			if c.ImagePullPolicy != "IfNotPresent" {
				t.Errorf("%s: imagePullPolicy = %q, want IfNotPresent", id, c.ImagePullPolicy)
			}
			if strings.HasSuffix(c.Image, ":latest") || !strings.Contains(c.Image, ":") {
				t.Errorf("%s: image %q must have a fixed tag", id, c.Image)
			}
		}
	}
}

// Liveness must not depend on anything outside the process, or a dependency
// outage restarts every service: app services use /healthz, which only reports
// that the process is up.
func TestAppLivenessIsHealthz(t *testing.T) {
	apps := 0
	for _, w := range workloads(loadBase(t)) {
		for _, c := range w.Spec.Template.Spec.Containers {
			if !strings.HasPrefix(c.Image, "casefile/") {
				continue
			}
			apps++
			for name, p := range map[string]map[string]any{"liveness": c.LivenessProbe, "readiness": c.ReadinessProbe} {
				get, _ := p["httpGet"].(map[string]any)
				if get["path"] != "/healthz" {
					t.Errorf("%s %s probe: path = %v, want /healthz", w.Metadata.Name, name, get["path"])
				}
			}
		}
	}
	if apps != 5 {
		t.Errorf("found %d app workloads, want 5", apps)
	}
}

var scrapeTarget = regexp.MustCompile(`job_name:\s*(\S+)\s+static_configs:\s+- targets:\s*\["([^"]+)"\]`)

// The Prometheus config is Compose's own file; check it scrapes every app
// service at the host and port its Kubernetes Service exposes.
func TestPrometheusScrapesEveryAppService(t *testing.T) {
	raw, err := os.ReadFile("prometheus/prometheus.yml")
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]string{}
	for _, m := range scrapeTarget.FindAllStringSubmatch(string(raw), -1) {
		targets[m[1]] = m[2]
	}
	objs := loadBase(t)
	svcPorts := map[string][]int{}
	for _, o := range objs {
		if o.Kind == "Service" {
			for _, p := range o.Spec.Ports {
				svcPorts[o.Metadata.Name] = append(svcPorts[o.Metadata.Name], p.Port)
			}
		}
	}
	for _, w := range workloads(objs) {
		app := false
		for _, c := range w.Spec.Template.Spec.Containers {
			app = app || strings.HasPrefix(c.Image, "casefile/")
		}
		if !app {
			continue
		}
		name := w.Metadata.Name
		target, ok := targets[name]
		if !ok {
			t.Errorf("prometheus.yml has no scrape job for %s", name)
			continue
		}
		host, port, _ := strings.Cut(target, ":")
		p, _ := strconv.Atoi(port)
		if host != name {
			t.Errorf("job %s scrapes %q, want host %s (the Service name)", name, target, name)
		}
		found := false
		for _, sp := range svcPorts[name] {
			found = found || sp == p
		}
		if !found {
			t.Errorf("job %s scrapes port %d but Service %s exposes %v", name, p, name, svcPorts[name])
		}
	}
}

// The kind overlay's NodePorts must be the ones cluster.yaml maps to the host.
func TestKindNodePortsAreMapped(t *testing.T) {
	overlay, err := os.ReadFile("k8s/overlays/kind/kustomization.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := os.ReadFile("k8s/overlays/kind/cluster.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ports := regexp.MustCompile(`value: (3\d{4})\}`).FindAllStringSubmatch(string(overlay), -1)
	if len(ports) < 8 {
		t.Fatalf("found %d nodePorts in the overlay, want at least 8", len(ports))
	}
	for _, m := range ports {
		if !strings.Contains(string(cluster), "containerPort: "+m[1]+",") {
			t.Errorf("nodePort %s is not mapped in cluster.yaml", m[1])
		}
	}
}

// scripts/kind-up.sh stamps and applies the app Deployments by this label on the
// Deployment itself (not the pod template); without it the image stamp matches
// nothing and a rebuilt image never rolls the pods.
func TestAppDeploymentsCarryTierLabel(t *testing.T) {
	n := 0
	for _, w := range workloads(loadBase(t)) {
		isApp := strings.HasPrefix(w.Spec.Template.Spec.Containers[0].Image, "casefile/")
		has := w.Metadata.Labels["casefile.dev/tier"] == "app"
		if isApp != has {
			t.Errorf("%s: app image = %v but metadata label casefile.dev/tier=app = %v", w.Metadata.Name, isApp, has)
		}
		if has {
			n++
		}
	}
	if n != 5 {
		t.Errorf("%d labelled app Deployments, want 5", n)
	}
}
