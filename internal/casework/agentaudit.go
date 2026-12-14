package casework

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
)

// The headers the triage agent sends on every request so its own audit entries
// (agent.tool_called, agent.guardrail.*) and the backoffice's request entry
// (agent.request) can be joined. They are claims by the agent, recorded as sent
// and truncated; the backoffice does not rely on them for anything.
const (
	HeaderToolCallID    = "X-Tool-Call-Id"
	HeaderModel         = "X-Agent-Model"
	HeaderPromptVersion = "X-Agent-Prompt-Version"

	maxCorrelationLength = 200
)

// AgentRequest is what the backoffice records about one request made with an
// agent credential.
type AgentRequest struct {
	Method string
	Path   string
	Query  string
	Status int
	// ResponseBytes and ResponseSHA256 describe the response body as sent, so
	// what the agent was shown can be checked against what it reported.
	ResponseBytes  int
	ResponseSHA256 string
	// CaseID is set when the path is under /v1/cases/{uuid}.
	CaseID        uuid.UUID
	ToolCallID    string
	Model         string
	PromptVersion string
}

// AgentRequestRecorder audits requests made with an agent credential.
type AgentRequestRecorder interface {
	RecordAgentRequest(ctx context.Context, actor authz.Actor, req AgentRequest) error
}

// RecordAgentRequest implements AgentRequestRecorder.
func (r *PostgresStore) RecordAgentRequest(ctx context.Context, actor authz.Actor, req AgentRequest) error {
	target := "request:" + req.Path
	if req.CaseID != uuid.Nil {
		target = audit.CaseTarget(req.CaseID.String())
	}
	return audit.Write(ctx, r.pool, audit.Entry{
		Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionAgentRequest, Target: target,
		After: map[string]any{
			"method": req.Method, "path": req.Path, "query": req.Query, "status": req.Status,
			"response_bytes": req.ResponseBytes, "response_sha256": req.ResponseSHA256,
			"tool_call_id": nilIfEmpty(req.ToolCallID), "model": nilIfEmpty(req.Model), "prompt_version": nilIfEmpty(req.PromptVersion),
		},
		CaseID: req.CaseID,
	})
}

// bufferedResponse holds a handler's response until its audit entry is written,
// so a request that could not be audited is not answered as if it had been.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newBufferedResponse() *bufferedResponse {
	return &bufferedResponse{header: http.Header{}, status: http.StatusOK}
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }

// flush sends the held response to w.
func (b *bufferedResponse) flush(w http.ResponseWriter) {
	for k, v := range b.header {
		w.Header()[k] = v
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}

// agentRequest describes the request and the response held in b.
func agentRequest(r *http.Request, b *bufferedResponse) AgentRequest {
	sum := sha256.Sum256(b.body.Bytes())
	req := AgentRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Status: b.status,
		ResponseBytes: b.body.Len(), ResponseSHA256: hex.EncodeToString(sum[:]),
		ToolCallID:    clip(r.Header.Get(HeaderToolCallID)),
		Model:         clip(r.Header.Get(HeaderModel)),
		PromptVersion: clip(r.Header.Get(HeaderPromptVersion)),
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/cases/"); ok {
		id, _, _ := strings.Cut(rest, "/")
		if u, err := uuid.Parse(id); err == nil {
			req.CaseID = u
		}
	}
	return req
}

func clip(s string) string {
	if utf8.RuneCountInString(s) <= maxCorrelationLength {
		return s
	}
	return string([]rune(s)[:maxCorrelationLength])
}
