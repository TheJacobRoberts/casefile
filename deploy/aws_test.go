package deploy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// These tests read the Terraform for the optional AWS demo (ticket #28) as text.
// They need no Terraform and no AWS: they pin the properties that must not
// regress, because the dev tokens are public and the backoffice must never be
// reachable from the internet.

func terraformSource(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob("terraform/*.tf")
	if err != nil || len(files) == 0 {
		t.Fatalf("no terraform files found: %v", err)
	}
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// Drop comments so prose cannot satisfy or trip a check.
		for _, line := range strings.Split(string(data), "\n") {
			if i := strings.Index(line, "#"); i >= 0 {
				line = line[:i]
			}
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

func TestAWSStackHasNoIngress(t *testing.T) {
	src := terraformSource(t)
	if regexp.MustCompile(`ingress\s*[{=]`).MatchString(src) {
		t.Error("an ingress block or attribute was found: the instance must have no inbound rule (reach it through SSM port forwarding)")
	}
	for _, banned := range []string{
		"aws_vpc_security_group_ingress_rule",
		"aws_security_group_rule",
	} {
		if strings.Contains(src, banned) {
			t.Errorf("%q found: the instance must have no inbound rule (reach it through SSM port forwarding)", banned)
		}
	}
}

func TestAWSInstanceHardening(t *testing.T) {
	src := terraformSource(t)
	for _, want := range []string{
		`http_tokens                 = "required"`,
		`http_put_response_hop_limit = 1`,
		`encrypted             = true`,
		`instance_initiated_shutdown_behavior = "terminate"`,
		"AmazonSSMManagedInstanceCore",
		"block_public_acls       = true",
		"block_public_policy     = true",
		"ignore_public_acls      = true",
		"restrict_public_buckets = true",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("terraform should contain %q", want)
		}
	}
	if strings.Contains(src, "AdministratorAccess") || regexp.MustCompile(`"\*"`).MatchString(src) {
		t.Error("the instance role must be least privilege: no AdministratorAccess and no wildcard")
	}
}

func TestAWSStackHasBudgetAndTags(t *testing.T) {
	src := terraformSource(t)
	if strings.Count(src, "notification {") != 3 {
		t.Error("the budget needs three notifications: 50% and 100% actual, 100% forecast")
	}
	for _, want := range []string{`project   = "casefile"`, `ephemeral = "true"`, "default_tags"} {
		if !strings.Contains(src, want) {
			t.Errorf("provider default_tags should contain %q", want)
		}
	}
	vars, err := os.ReadFile("terraform/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)variable "budget_email" \{.*?\n\}`).FindString(string(vars))
	if block == "" || regexp.MustCompile(`(?m)^\s*default\s*=`).MatchString(block) {
		t.Error("budget_email must exist and have no default")
	}
}

func TestAWSStackNeverTakesTheAnthropicKey(t *testing.T) {
	files, _ := filepath.Glob("terraform/*.tf")
	files = append(files, "terraform/user-data.sh.tftpl", "aws/compose.aws.yaml")
	valueRE := regexp.MustCompile(`ANTHROPIC_API_KEY\s*[:=]\s*(\S.*)`)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		for _, m := range valueRE.FindAllStringSubmatch(s, -1) {
			if strings.TrimSpace(m[1]) != `""` {
				t.Errorf("%s sets ANTHROPIC_API_KEY to %q: it must only be blanked", f, m[1])
			}
		}
		if regexp.MustCompile(`(?m)^\s*env_file\s*:`).MatchString(s) {
			t.Errorf("%s uses env_file: a .env file with the key could reach the instance", f)
		}
		if f == "aws/compose.aws.yaml" && !strings.Contains(s, "TRIAGE_MODEL: stub") {
			t.Errorf("%s must pin the stub model", f)
		}
	}
}

func TestNoTerraformStateOrVarsAreTracked(t *testing.T) {
	out, err := exec.Command("git", "ls-files", "terraform").CombinedOutput()
	if err != nil {
		t.Skipf("git not available: %v", err)
	}
	for _, f := range strings.Fields(string(out)) {
		if strings.Contains(f, ".tfstate") || strings.HasSuffix(f, ".tfvars") || strings.Contains(f, "/.terraform/") {
			t.Errorf("%s must not be tracked", f)
		}
	}
}
