package triage_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

func TestClientSendsTheBearerTokenAndMapsStatuses(t *testing.T) {
	var got []string
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		switch {
		case r.URL.Path == "/v1/cases/missing/recommendation":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"case not found"}`))
		case r.URL.Path == "/v1/cases/plain404/recommendation":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/cases/c1/recommendation":
			w.WriteHeader(http.StatusOK) // already existed
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/v1/cases/c1/recommendation":
			_, _ = w.Write([]byte(`{"recommendation":{"verdict":"fraud"}}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	c := triage.NewClient(srv.URL+"/", "tok")
	ctx := context.Background()

	rec, err := c.Recommendation(ctx, "c1")
	if err != nil || rec == nil || rec.Verdict != "fraud" {
		t.Fatalf("Recommendation = %+v, %v", rec, err)
	}
	if _, err := c.Recommendation(ctx, "missing"); !errors.Is(err, triage.ErrCaseNotFound) {
		t.Errorf("404: %v, want ErrCaseNotFound", err)
	}
	var he404 *triage.HTTPError
	if _, err := c.Recommendation(ctx, "plain404"); errors.Is(err, triage.ErrCaseNotFound) || !errors.As(err, &he404) || he404.Status != 404 {
		t.Errorf("plain 404: %v, want an HTTPError that is not ErrCaseNotFound", err)
	}
	created, err := c.WriteRecommendation(ctx, "c1", triage.Recommendation{Verdict: "fraud", EvidenceIDs: []string{}})
	if err != nil || created {
		t.Errorf("existing: created %v, %v", created, err)
	}
	created, err = c.WriteRecommendation(ctx, "c2", triage.Recommendation{Verdict: "fraud"})
	if err != nil || !created {
		t.Errorf("new: created %v, %v", created, err)
	}
	if err := c.RecordToolCall(ctx, "c2", triage.ToolCallRecord{Tool: "get_case", Input: json.RawMessage(`{}`), Output: json.RawMessage(`{}`)}); err != nil {
		t.Error(err)
	}
	var he *triage.HTTPError
	if _, err := c.GetCase(ctx, "c3"); !errors.As(err, &he) || he.Status != 500 {
		t.Errorf("500: %v", err)
	}
	if len(got) != 7 {
		t.Fatalf("made %d requests, want 7: %v", len(got), got)
	}
	for _, g := range got {
		if !strings.HasSuffix(g, " Bearer tok") {
			t.Errorf("request %q lacks the bearer token", g)
		}
	}
	if got[5] != "POST /v1/cases/c2/tool-calls Bearer tok" {
		t.Errorf("request 5 = %q", got[5])
	}
	if bodies[3] == "" || !json.Valid([]byte(bodies[3])) {
		t.Errorf("recommendation body = %q", bodies[3])
	}
}
