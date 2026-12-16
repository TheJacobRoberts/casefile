package evals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// RecordingFormat is the version of the recording file layout.
const RecordingFormat = 1

// ErrDiverged is returned by a replayed model when the agent no longer asks it
// what was recorded: the prompt, a tool description or the case's fixture changed
// since the recording, or the agent loop makes different calls. The run fails
// clearly; refresh the recordings (README.md).
var ErrDiverged = errors.New("recording diverged")

// ErrStale is returned for a recording made with another prompt version.
var ErrStale = errors.New("stale recording")

// Recording is the model's side of one case's run: every response it gave, in
// order, each with a hash of the request it answered. It holds no request
// bodies, headers or keys, and no provider data (the Claude adapter's raw
// content blocks, thinking included): replay does not need them.
type Recording struct {
	Format        int    `json:"format"`
	CaseID        string `json:"case_id"`
	PromptVersion string `json:"prompt_version"`
	// Model is the name the agent asked for (Model.Name()), which it stores on
	// the recommendation and prices by.
	Model      string `json:"model"`
	RecordedAt string `json:"recorded_at"`
	Turns      []Turn `json:"turns"`
}

// Turn is one model call.
type Turn struct {
	// RequestSHA256 hashes the system prompt, the tool definitions and the
	// conversation (provider data excluded) of the request this answered.
	RequestSHA256 string           `json:"request_sha256"`
	Response      RecordedResponse `json:"response"`
}

// RecordedResponse is a triage.Response without provider data.
type RecordedResponse struct {
	Text      string            `json:"text,omitempty"`
	ToolCalls []triage.ToolCall `json:"tool_calls,omitempty"`
	Usage     RecordedUsage     `json:"usage"`
	Model     string            `json:"model,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
	Refusal   *RecordedRefusal  `json:"refusal,omitempty"`
}

// RecordedUsage mirrors triage.Usage.
type RecordedUsage struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	CacheRead  int `json:"cache_read_tokens"`
	CacheWrite int `json:"cache_write_tokens"`
}

// RecordedRefusal mirrors triage.Refusal.
type RecordedRefusal struct {
	Category    string `json:"category"`
	Explanation string `json:"explanation"`
}

func toRecorded(r triage.Response) RecordedResponse {
	out := RecordedResponse{
		Text: r.Text, ToolCalls: r.ToolCalls, Model: r.Model, Truncated: r.Truncated,
		Usage: RecordedUsage{Input: r.Usage.InputTokens, Output: r.Usage.OutputTokens, CacheRead: r.Usage.CacheReadTokens, CacheWrite: r.Usage.CacheWriteTokens},
	}
	if r.Refusal != nil {
		out.Refusal = &RecordedRefusal{Category: r.Refusal.Category, Explanation: r.Refusal.Explanation}
	}
	return out
}

func (r RecordedResponse) response() triage.Response {
	out := triage.Response{
		Text: r.Text, ToolCalls: r.ToolCalls, Model: r.Model, Truncated: r.Truncated,
		Usage: triage.Usage{InputTokens: r.Usage.Input, OutputTokens: r.Usage.Output, CacheReadTokens: r.Usage.CacheRead, CacheWriteTokens: r.Usage.CacheWrite},
	}
	if r.Refusal != nil {
		out.Refusal = &triage.Refusal{Category: r.Refusal.Category, Explanation: r.Refusal.Explanation}
	}
	return out
}

// RequestHash fingerprints what a model is asked: the system prompt, the tool
// definitions and the conversation. Provider data and the output cap are left
// out: the first is opaque and not recorded, the second follows from the usage.
func RequestHash(req triage.Request) string {
	msgs := make([]triage.Message, len(req.Messages))
	for i, m := range req.Messages {
		m.ProviderData = nil
		msgs[i] = m
	}
	b, _ := json.Marshal(struct {
		System   string           `json:"system"`
		Tools    []triage.ToolDef `json:"tools"`
		Messages []triage.Message `json:"messages"`
	}{req.System, req.Tools, msgs})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Recorder wraps a live model and keeps every turn. Save the recording only
// after the case ran to completion.
type Recorder struct {
	Inner triage.Model

	mu    sync.Mutex
	turns []Turn
}

// Name implements triage.Model.
func (r *Recorder) Name() string { return r.Inner.Name() }

// Generate implements triage.Model.
func (r *Recorder) Generate(ctx context.Context, req triage.Request) (triage.Response, error) {
	resp, err := r.Inner.Generate(ctx, req)
	if err != nil {
		return resp, err
	}
	r.mu.Lock()
	r.turns = append(r.turns, Turn{RequestSHA256: RequestHash(req), Response: toRecorded(resp)})
	r.mu.Unlock()
	return resp, nil
}

// Recording returns what was recorded for the case.
func (r *Recorder) Recording(caseID string, now time.Time) *Recording {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &Recording{
		Format: RecordingFormat, CaseID: caseID, PromptVersion: triage.PromptVersion, Model: r.Inner.Name(),
		RecordedAt: now.UTC().Format(time.RFC3339), Turns: append([]Turn(nil), r.turns...),
	}
}

// Replay is a triage.Model that answers from a recording, deterministically.
type Replay struct {
	rec *Recording

	mu   sync.Mutex
	next int
}

// NewReplay replays rec.
func NewReplay(rec *Recording) *Replay { return &Replay{rec: rec} }

// Name implements triage.Model.
func (r *Replay) Name() string { return r.rec.Model }

// Generate implements triage.Model. A request that is not the one recorded, or a
// call past the end of the recording, fails with ErrDiverged.
func (r *Replay) Generate(_ context.Context, req triage.Request) (triage.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.next >= len(r.rec.Turns) {
		return triage.Response{}, fmt.Errorf("%w: case %s: the agent made model call %d but %d were recorded", ErrDiverged, r.rec.CaseID, r.next+1, len(r.rec.Turns))
	}
	t := r.rec.Turns[r.next]
	if got := RequestHash(req); got != t.RequestSHA256 {
		return triage.Response{}, fmt.Errorf("%w: case %s: model call %d is not the request that was recorded (prompt, tool definitions, fixture or agent loop changed)", ErrDiverged, r.rec.CaseID, r.next+1)
	}
	r.next++
	return t.Response.response(), nil
}

// Unused is how many recorded turns the agent did not ask for.
func (r *Replay) Unused() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.rec.Turns) - r.next
}

// CheckCurrent reports an ErrStale for a recording made with another prompt
// version or file format.
func (r *Recording) CheckCurrent() error {
	switch {
	case r.Format != RecordingFormat:
		return fmt.Errorf("%w: case %s has format %d, want %d", ErrStale, r.CaseID, r.Format, RecordingFormat)
	case r.PromptVersion != triage.PromptVersion:
		return fmt.Errorf("%w: case %s was recorded with prompt %s, the agent is at %s", ErrStale, r.CaseID, r.PromptVersion, triage.PromptVersion)
	case len(r.Turns) == 0:
		return fmt.Errorf("%w: case %s has no turns", ErrStale, r.CaseID)
	}
	return nil
}

func recordingFile(caseID string) string { return caseID + ".json" }

// LoadRecording reads the recording for a case from fsys (the directory of
// recordings). A missing file is an error wrapping fs.ErrNotExist.
func LoadRecording(fsys fs.FS, caseID string) (*Recording, error) {
	b, err := fs.ReadFile(fsys, recordingFile(caseID))
	if err != nil {
		return nil, err
	}
	var rec Recording
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("recording %s: %w", caseID, err)
	}
	if rec.CaseID != caseID {
		return nil, fmt.Errorf("recording %s: holds case %q", caseID, rec.CaseID)
	}
	return &rec, nil
}

// SaveRecording writes rec to dir, refusing a recording that holds any of
// secrets or anything that looks like a credential.
func SaveRecording(dir string, rec *Recording, secrets ...string) error {
	b, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := ScanForSecrets(b, secrets...); err != nil {
		return fmt.Errorf("not writing the recording for %s: %w", rec.CaseID, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, recordingFile(rec.CaseID)), b, 0o644)
}

var secretPatterns = regexp.MustCompile(`(?i)sk-ant-|x-api-key|anthropic-version|authorization:|bearer [a-z0-9._-]{8,}`)

// ScanForSecrets fails if b holds a credential-looking string, a request header
// name, or any of the given secret values (those of 8 or more characters). The
// error never includes the match.
func ScanForSecrets(b []byte, secrets ...string) error {
	if secretPatterns.Match(b) {
		return errors.New("it matches a credential or request-header pattern")
	}
	for _, s := range secrets {
		if len(s) >= 8 && bytes.Contains(b, []byte(s)) {
			return errors.New("it contains a secret value")
		}
	}
	return nil
}

// RecordedCases returns the case IDs that have a recording in fsys.
func RecordedCases(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok && !e.IsDir() {
			out = append(out, n)
		}
	}
	return out, nil
}
