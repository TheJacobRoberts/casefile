package deploy_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

type alertRule struct {
	Alert       string            `yaml:"alert"`
	Record      string            `yaml:"record"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

type ruleFile struct {
	Groups []struct {
		Name  string      `yaml:"name"`
		Rules []alertRule `yaml:"rules"`
	} `yaml:"groups"`
}

func loadRules(t *testing.T) []alertRule {
	t.Helper()
	raw, err := os.ReadFile("prometheus/alerts.yml")
	if err != nil {
		t.Fatal(err)
	}
	var f ruleFile
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatalf("alerts.yml: %v", err)
	}
	var out []alertRule
	for _, g := range f.Groups {
		out = append(out, g.Rules...)
	}
	if len(out) == 0 {
		t.Fatal("alerts.yml has no rules")
	}
	return out
}

// GitHub's heading anchor: lower case, punctuation dropped, spaces to hyphens.
func slug(heading string) string {
	s := strings.ToLower(strings.TrimSpace(heading))
	s = regexp.MustCompile(`[^a-z0-9 _-]`).ReplaceAllString(s, "")
	return strings.ReplaceAll(s, " ", "-")
}

const runbookPrefix = "https://github.com/TheJacobRoberts/casefile/blob/main/"

// Every alert says how bad it is, what is wrong, and where to look, and the
// runbook link points at a file (and heading) that exists in the repo. Every
// expression uses only series the code registers, Prometheus adds (up), or
// the alert state itself (ALERTS).
func TestAlertRulesAreCompleteAndQueryRegisteredMetrics(t *testing.T) {
	registered := registeredMetrics(t)
	seen := map[string]bool{}
	for _, r := range loadRules(t) {
		if r.Alert == "" {
			t.Errorf("rule %q: only alerting rules are expected", r.Record)
			continue
		}
		if seen[r.Alert] {
			t.Errorf("duplicate alert %s", r.Alert)
		}
		seen[r.Alert] = true
		if r.For == "" {
			t.Errorf("%s: no `for`, so one bad sample would fire it", r.Alert)
		}
		if r.Labels["severity"] == "" {
			t.Errorf("%s: no severity label", r.Alert)
		}
		for _, k := range []string{"summary", "description", "runbook_url"} {
			if strings.TrimSpace(r.Annotations[k]) == "" {
				t.Errorf("%s: no %s annotation", r.Alert, k)
			}
		}
		if url, ok := strings.CutPrefix(r.Annotations["runbook_url"], runbookPrefix); !ok {
			t.Errorf("%s: runbook_url must start with %s", r.Alert, runbookPrefix)
		} else {
			path, anchor, _ := strings.Cut(url, "#")
			body, err := os.ReadFile(filepath.Join("..", path)) //nolint:gosec // repo file
			switch {
			case err != nil:
				t.Errorf("%s: runbook %s: %v", r.Alert, path, err)
			case !strings.HasPrefix(path, "docs/runbooks/"):
				t.Errorf("%s: runbook %s is not under docs/runbooks/", r.Alert, path)
			case anchor != "" && !hasHeading(string(body), anchor):
				t.Errorf("%s: runbook %s has no heading for #%s", r.Alert, path, anchor)
			}
		}
		for _, m := range metricsIn(r.Expr) {
			if m != "ALERTS" && !registered.has(m) {
				t.Errorf("%s: queries %q, which no code registers", r.Alert, m)
			}
		}
		if len(metricsIn(r.Expr)) == 0 {
			t.Errorf("%s: expression selects no metric", r.Alert)
		}
	}
}

func hasHeading(md, anchor string) bool {
	for _, line := range strings.Split(md, "\n") {
		if h, ok := strings.CutPrefix(line, "#"); ok && slug(strings.TrimLeft(h, "# ")) == anchor {
			return true
		}
	}
	return false
}

// The rule scan must not wave through a series nothing registers.
func TestAlertScanRejectsUnknownSeries(t *testing.T) {
	cat := registeredMetrics(t)
	for _, expr := range []string{`absent(kafka_consumer_lag_bogus)`, `max by (a) (outbox_age) > 1`} {
		bad := false
		for _, m := range metricsIn(expr) {
			bad = bad || !cat.has(m)
		}
		if !bad {
			t.Errorf("%q should reference an unregistered series", expr)
		}
	}
}

// Prometheus loads the rules file and Compose mounts it where the config says.
func TestPrometheusLoadsAlertRules(t *testing.T) {
	prom, err := os.ReadFile("prometheus/prometheus.yml")
	if err != nil {
		t.Fatal(err)
	}
	compose, err := os.ReadFile("../compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prom), "/etc/prometheus/alerts.yml") {
		t.Error("prometheus.yml does not list /etc/prometheus/alerts.yml under rule_files")
	}
	if !strings.Contains(string(compose), "./deploy/prometheus/alerts.yml:/etc/prometheus/alerts.yml") {
		t.Error("compose.yaml does not mount alerts.yml into the prometheus container")
	}
}

var imageRE = regexp.MustCompile(`image:\s*(prom/prometheus:\S+)`)

// promtool runs from the same pinned image Compose uses, so the check matches
// the Prometheus that loads the rules, and nothing is installed globally.
func promtool(t *testing.T, args ...string) {
	t.Helper()
	compose, err := os.ReadFile("../compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := imageRE.FindSubmatch(compose)
	if m == nil {
		t.Fatal("no prom/prometheus image in compose.yaml")
	}
	dir, err := filepath.Abs("prometheus")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	full := append([]string{"run", "--rm", "--entrypoint", "promtool", "-v", dir + ":/etc/prometheus:ro", "-w", "/etc/prometheus", string(m[1])}, args...)
	out, err := exec.CommandContext(ctx, "docker", full...).CombinedOutput() //nolint:gosec // fixed arguments, pinned image from compose.yaml
	if err != nil {
		t.Fatalf("promtool %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// promtool validates the config and rules, then runs the unit tests in
// alerts_test.yml (lag growing then recovering, the monitor down, a stuck
// outbox row, a failing scorer). Needs Docker.
func TestAlertRulesPromtoolChecksAndUnitTests(t *testing.T) {
	if testing.Short() {
		t.Skip("needs Docker")
	}
	promtool(t, "check", "config", "prometheus.yml")
	promtool(t, "test", "rules", "alerts_test.yml")
}
