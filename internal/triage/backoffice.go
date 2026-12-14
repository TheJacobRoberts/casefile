package triage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// API is the backoffice HTTP API as the agent uses it: reads for the tools, and
// the two writes the agent's credential allows (a recommendation and the audit
// record of a tool call). There is nothing else to call.
type API interface {
	// GetCase returns the case JSON (GET /v1/cases/{id}).
	GetCase(ctx context.Context, caseID string) (json.RawMessage, error)
	// Timeline returns GET /v1/cases/{id}/events.
	Timeline(ctx context.Context, caseID string) (json.RawMessage, error)
	// Account returns GET /v1/cases/{id}/account with at most limit payments.
	Account(ctx context.Context, caseID string, limit int) (json.RawMessage, error)
	// ListCases returns GET /v1/cases for a rule, any status.
	ListCases(ctx context.Context, rule string, limit int) (json.RawMessage, error)
	// Recommendation returns the case's stored recommendation, or nil if none.
	Recommendation(ctx context.Context, caseID string) (*Recommendation, error)
	// WriteRecommendation stores the recommendation. created is false when the
	// case already had one (the existing one wins).
	WriteRecommendation(ctx context.Context, caseID string, r Recommendation) (created bool, err error)
	// RecordToolCall asks the backoffice to audit a tool call as an agent entry.
	RecordToolCall(ctx context.Context, caseID string, c ToolCallRecord) error
	// RecordGuardrail asks the backoffice to audit a guardrail outcome (a retry, an
	// invalid answer, a hit limit, a forced manual triage) as an agent entry.
	RecordGuardrail(ctx context.Context, caseID string, g GuardrailRecord) error
}

// Recommendation is the agent's advice, as sent to and returned by the backoffice.
type Recommendation struct {
	Verdict       string   `json:"verdict"`
	Confidence    float64  `json:"confidence"`
	Reasoning     string   `json:"reasoning"`
	EvidenceIDs   []string `json:"evidence_ids"`
	Model         string   `json:"model"`
	PromptVersion string   `json:"prompt_version"`
}

// Verdicts.
const (
	VerdictFraud             = "fraud"
	VerdictLegitimate        = "legitimate"
	VerdictNeedsManualTriage = "needs_manual_triage"
)

// ToolCallRecord is what the agent reports for each tool call it makes.
type ToolCallRecord struct {
	Tool          string          `json:"tool"`
	Input         json.RawMessage `json:"input"`
	Output        json.RawMessage `json:"output"`
	IsError       bool            `json:"is_error"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"prompt_version"`
	// ToolCallID is the model's ID for the call; also sent as X-Tool-Call-Id.
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// GuardrailRecord is one guardrail outcome the agent reports. Event is one of
// invalid_output, unknown_evidence, retry, limit_exceeded, manual_triage and
// tool_refused; Detail is a JSON object.
type GuardrailRecord struct {
	Event         string          `json:"event"`
	Detail        json.RawMessage `json:"detail"`
	Model         string          `json:"model"`
	PromptVersion string          `json:"prompt_version"`
}

// Correlation is what the client sends on every request as headers, so the
// backoffice's request audit entry can be joined to the agent's own entries.
type Correlation struct {
	ToolCallID    string
	Model         string
	PromptVersion string
}

type correlationKey struct{}

// WithCorrelation returns ctx whose Client requests carry c. A field left empty
// keeps the value from an earlier WithCorrelation on ctx.
func WithCorrelation(ctx context.Context, c Correlation) context.Context {
	prev, _ := ctx.Value(correlationKey{}).(Correlation)
	if c.ToolCallID == "" {
		c.ToolCallID = prev.ToolCallID
	}
	if c.Model == "" {
		c.Model = prev.Model
	}
	if c.PromptVersion == "" {
		c.PromptVersion = prev.PromptVersion
	}
	return context.WithValue(ctx, correlationKey{}, c)
}

// Header names of the correlation headers; the backoffice (internal/casework)
// records them.
const (
	headerToolCallID    = "X-Tool-Call-Id"
	headerModel         = "X-Agent-Model"
	headerPromptVersion = "X-Agent-Prompt-Version"
)

// HTTPError is a non-2xx answer from the backoffice.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("backoffice answered %d: %s", e.Status, e.Body)
}

// ErrCaseNotFound means the backoffice answered that it has no such case: a 404
// with its JSON error body {"error":"case not found"}. Any other 404 (a route
// miss from a backoffice of another version, a proxy's page) is an *HTTPError,
// not this: it says nothing about the case.
var ErrCaseNotFound = errors.New("case not found")

// caseNotFoundBody reports whether b is the backoffice's case-not-found error.
func caseNotFoundBody(b []byte) bool {
	var e struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(b, &e) == nil && e.Error == "case not found"
}

// Client implements API over HTTP with a bearer token. Its transport propagates
// the trace context, so the agent's calls join the case's trace.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient returns a Client for the backoffice at baseURL (no trailing slash
// needed) authenticating with token.
func NewClient(baseURL, token string) *Client {
	return &Client{
		base: trimSlash(baseURL), token: token,
		http: &http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport), Timeout: 30 * time.Second},
	}
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

func (c *Client) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c, ok := ctx.Value(correlationKey{}).(Correlation); ok {
		for h, v := range map[string]string{headerToolCallID: c.ToolCallID, headerModel: c.Model, headerPromptVersion: c.PromptVersion} {
			if v != "" {
				req.Header.Set(h, v)
			}
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, b, err
}

// call returns the response body of a 2xx answer, ErrCaseNotFound for the
// backoffice's case-not-found 404 and an *HTTPError otherwise.
func (c *Client) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	status, b, err := c.do(ctx, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	if status == http.StatusNotFound && caseNotFoundBody(b) {
		return status, nil, fmt.Errorf("%w: %s", ErrCaseNotFound, path)
	}
	if status < 200 || status > 299 {
		return status, nil, &HTTPError{Status: status, Body: string(b)}
	}
	return status, b, nil
}

func (c *Client) get(ctx context.Context, path string) (json.RawMessage, error) {
	_, b, err := c.call(ctx, http.MethodGet, path, nil)
	return b, err
}

// GetCase implements API.
func (c *Client) GetCase(ctx context.Context, id string) (json.RawMessage, error) {
	return c.get(ctx, "/v1/cases/"+url.PathEscape(id))
}

// Timeline implements API.
func (c *Client) Timeline(ctx context.Context, id string) (json.RawMessage, error) {
	return c.get(ctx, "/v1/cases/"+url.PathEscape(id)+"/events")
}

// Account implements API.
func (c *Client) Account(ctx context.Context, id string, limit int) (json.RawMessage, error) {
	return c.get(ctx, "/v1/cases/"+url.PathEscape(id)+"/account?limit="+strconv.Itoa(limit))
}

// ListCases implements API.
func (c *Client) ListCases(ctx context.Context, rule string, limit int) (json.RawMessage, error) {
	q := url.Values{"status": {""}, "rule": {rule}, "limit": {strconv.Itoa(limit)}}
	return c.get(ctx, "/v1/cases?"+q.Encode())
}

// Recommendation implements API.
func (c *Client) Recommendation(ctx context.Context, id string) (*Recommendation, error) {
	b, err := c.get(ctx, "/v1/cases/"+url.PathEscape(id)+"/recommendation")
	if err != nil {
		return nil, err
	}
	var out struct {
		Recommendation *Recommendation `json:"recommendation"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("decode recommendation: %w", err)
	}
	return out.Recommendation, nil
}

// WriteRecommendation implements API.
func (c *Client) WriteRecommendation(ctx context.Context, id string, r Recommendation) (bool, error) {
	status, _, err := c.call(ctx, http.MethodPost, "/v1/cases/"+url.PathEscape(id)+"/recommendation", r)
	return status == http.StatusCreated, err
}

// RecordToolCall implements API.
func (c *Client) RecordToolCall(ctx context.Context, id string, call ToolCallRecord) error {
	_, _, err := c.call(ctx, http.MethodPost, "/v1/cases/"+url.PathEscape(id)+"/tool-calls", call)
	return err
}

// RecordGuardrail implements API.
func (c *Client) RecordGuardrail(ctx context.Context, id string, g GuardrailRecord) error {
	_, _, err := c.call(ctx, http.MethodPost, "/v1/cases/"+url.PathEscape(id)+"/guardrail-events", g)
	return err
}
