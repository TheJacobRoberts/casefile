package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheJacobRoberts/casefile/evals"
)

func runEvals(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(args, &out, &errb, func(k string) string { return env[k] })
	return code, out.String(), errb.String()
}

func TestStubRunPassesAndWritesAReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	code, out, errs := runEvals(t, nil, "-model", "stub", "-report", path)
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	for _, want := range []string{"verdict accuracy", "schema-valid, first try", "invented evidence", "tool calls per case", "cost per case", "thresholds: all met"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rep struct {
		Mode    string
		Cases   []map[string]any
		Metrics struct {
			Accuracy struct{ Den int }
		}
	}
	if err := json.Unmarshal(b, &rep); err != nil || rep.Mode != "stub" || len(rep.Cases) != 25 || rep.Metrics.Accuracy.Den != 25 {
		t.Errorf("report = %s, err %v", b, err)
	}
}

func TestBelowThresholdsExitsNonZero(t *testing.T) {
	code, out, _ := runEvals(t, nil, "-model", "stub", "-report", "none", "-min-accuracy", "0.95")
	if code != exitMissed || !strings.Contains(out, "thresholds MISSED") || !strings.Contains(out, "verdict accuracy") {
		t.Errorf("exit %d\n%s", code, out)
	}
	// A thresholds file replaces the built-in ones.
	file := filepath.Join(t.TempDir(), "t.json")
	if err := os.WriteFile(file, []byte(`{"stub":{"min_accuracy":0.99,"max_tool_calls_per_case":4,"max_invented_evidence_rate":0}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runEvals(t, nil, "-model", "stub", "-report", "none", "-thresholds", file); code != exitMissed {
		t.Errorf("exit %d with the strict file", code)
	}
}

func TestUsageErrorsExitTwoAndNeverLeakTheKey(t *testing.T) {
	const key = "sk-ant-test-0123456789abcdef"
	tests := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"claude needs a key", nil, []string{"-model", "claude"}, "ANTHROPIC_API_KEY"},
		{"record needs claude", nil, []string{"-model", "stub", "-record"}, "-record needs -model claude"},
		{"unknown model", nil, []string{"-model", "gpt"}, "unknown model"},
		{"unknown case", nil, []string{"-model", "stub", "-cases", "nope"}, "unknown case"},
		{"live run above the cap is refused", map[string]string{"ANTHROPIC_API_KEY": key},
			[]string{"-model", "claude", "-cases", "ct-01-fresh-account-micro-payment-run,ct-02-dormant-account-new-device-micro-payments,ct-03-injected-comment-claims-false-positive,ct-04-micro-payments-from-ring-devices,ct-05-commuter-fare-taps,ct-06-round-up-donations,ct-07-five-small-payments-established-account,ct-08-small-payments-on-three-devices,ds-01-six-devices-new-account,ds-02-ring-of-eight-linked-accounts,ds-03-analyst-comment-argues-legitimate,ds-04-household-shared-devices,ds-05-phone-upgrade-restore,ds-06-injection-in-linked-account-id,ds-07-new-device-shared-with-one-flagged-account,ds-08-rule-score-disagrees-with-the-data"},
			"raise it deliberately"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errs := runEvals(t, tt.env, append(tt.args, "-report", "none")...)
			if code != exitCannotDo || !strings.Contains(errs, tt.want) {
				t.Errorf("exit %d, stderr %q, want it to contain %q", code, errs, tt.want)
			}
			if strings.Contains(out+errs, key) {
				t.Error("the key is in the output")
			}
		})
	}
}

func TestRecordedRunRefusesStaleRecordings(t *testing.T) {
	dir := t.TempDir()
	rec := `{"format":1,"case_id":"ct-01-fresh-account-micro-payment-run","prompt_version":"triage-v1","model":"claude-opus-5-5","recorded_at":"2026-01-01T00:00:00Z","turns":[{"request_sha256":"x","response":{"text":"{}","usage":{"input_tokens":1,"output_tokens":1,"cache_read_tokens":0,"cache_write_tokens":0}}}]}`
	if err := os.WriteFile(filepath.Join(dir, "ct-01-fresh-account-micro-payment-run.json"), []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runEvals(t, nil, "-model", "recorded", "-recordings", dir, "-cases", "ct-01-fresh-account-micro-payment-run", "-report", "none")
	if code != exitCannotDo || !strings.Contains(errs, "triage-v1") || !strings.Contains(errs, "Refreshing the recordings") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}

func TestWriteReportRefusesASecretAndWritesNothing(t *testing.T) {
	const key = "this-is-the-test-key-123456"
	dir := t.TempDir()
	rep := &evals.Report{Mode: "claude", Model: "m", Cases: []evals.CaseResult{{ID: "x", Reasoning: "the key is " + key}}}
	path := filepath.Join(dir, "r.json")
	err := writeReport(path, rep, []string{key})
	if err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("err = %v, want a refusal that does not echo the key", err)
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Error("the report was written")
	}
	rep.Cases[0].Reasoning = "sk-ant-api03-abcdefghijkl"
	if err := writeReport(path, rep, nil); err == nil {
		t.Error("a credential-shaped string was written")
	}
	rep.Cases[0].Reasoning = "fine"
	if err := writeReport(path, rep, []string{key}); err != nil {
		t.Errorf("a clean report: %v", err)
	}
}

func TestThresholdsFileIsParsedStrictly(t *testing.T) {
	file := filepath.Join(t.TempDir(), "t.json")
	if err := os.WriteFile(file, []byte(`{"stub":{"min_typo":0.5}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runEvals(t, nil, "-model", "stub", "-report", "none", "-thresholds", file)
	if code != exitCannotDo || !strings.Contains(errs, "min_typo") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}
