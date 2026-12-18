package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestStubIsTheDefaultAndNeedsNoKey(t *testing.T) {
	m, err := newModel("stub", env(nil), logging.New(&bytes.Buffer{}, "test"))
	if err != nil || !strings.HasPrefix(m.Name(), "stub") {
		t.Fatalf("model = %v, err = %v", m, err)
	}
}

func TestClaudeWithoutAKeyFailsFastNamingOnlyTheVariable(t *testing.T) {
	_, err := newModel("claude", env(nil), logging.New(&bytes.Buffer{}, "test"))
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheKeyIsNeverLoggedOrReturnedInAnError(t *testing.T) {
	const key = "sk-ant-test-LOGGED-SECRET"
	var buf bytes.Buffer
	m, err := newModel("claude", env(map[string]string{"ANTHROPIC_API_KEY": key, "CLAUDE_MODEL": "claude-opus-5-5"}), logging.New(&buf, "test"))
	if err != nil || m.Name() != "claude-opus-5-5" {
		t.Fatalf("model = %v, err = %v", m, err)
	}
	if !strings.Contains(buf.String(), "claude model configured") {
		t.Errorf("log = %q", buf.String())
	}
	if strings.Contains(buf.String(), key) {
		t.Errorf("the log contains the key: %s", buf.String())
	}
	if _, err := newModel("claude", env(map[string]string{"ANTHROPIC_API_KEY": key, "CLAUDE_EFFORT": "turbo"}), logging.New(&buf, "test")); err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("bad effort err = %v", err)
	}
}
