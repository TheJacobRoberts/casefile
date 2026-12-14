package casework_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry/testtrace"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func TestBackofficeCaseQueue(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	// Seed through the shared queries; the order sets creation age.
	for _, c := range []struct {
		account, rule string
		score         int
	}{
		{"acc-old-low", "card_testing", 60},
		{"acc-high", "card_testing", 90},
		{"acc-other-rule", "device_sharing", 70},
		{"acc-new-low", "card_testing", 60},
	} {
		if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: c.account}); err != nil {
			t.Fatal(err)
		}
		if _, err := q.OpenCase(ctx, sqlc.OpenCaseParams{
			TenantID: tenant.NorthwindPay, AccountID: c.account, Rule: c.rule, Score: int32(c.score), //nolint:gosec // test data
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A closed case, created last: only status filters other than open show it.
	if err := q.UpsertAccount(ctx, sqlc.UpsertAccountParams{TenantID: tenant.NorthwindPay, ID: "acc-closed"}); err != nil {
		t.Fatal(err)
	}
	closed, err := q.OpenCase(ctx, sqlc.OpenCaseParams{TenantID: tenant.NorthwindPay, AccountID: "acc-closed", Rule: "card_testing", Score: 60})
	if err != nil {
		t.Fatal(err)
	}
	resolution := "legitimate"
	if _, err := q.CloseCase(ctx, sqlc.CloseCaseParams{TenantID: tenant.NorthwindPay, ID: closed.ID, Resolution: &resolution}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, logging.New(io.Discard, "test"), prometheus.NewRegistry()))
	defer srv.Close()

	get := func(path string) (int, []byte) {
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+devusers.Analyst1.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	accounts := func(path string) []string {
		status, b := get(path)
		if status != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, status, b)
		}
		var l struct{ Cases []casework.Case }
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range l.Cases {
			out = append(out, c.AccountID)
		}
		return out
	}
	equal := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}

	tests := []struct {
		name, path string
		want       []string
	}{
		{"sorted by score then age", "/v1/cases", []string{"acc-high", "acc-other-rule", "acc-old-low", "acc-new-low"}},
		{"filtered by rule", "/v1/cases?rule=card_testing", []string{"acc-high", "acc-old-low", "acc-new-low"}},
		{"closed filter", "/v1/cases?status=closed", []string{"acc-closed"}},
		{"empty status returns every status", "/v1/cases?status=", []string{"acc-high", "acc-other-rule", "acc-old-low", "acc-new-low", "acc-closed"}},
		{"limit", "/v1/cases?limit=1", []string{"acc-high"}},
	}
	for _, tt := range tests {
		if got := accounts(tt.path); !equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}

	if status, _ := get("/v1/cases?status=bogus"); status != http.StatusBadRequest {
		t.Errorf("bad status filter: %d, want 400", status)
	}
	if status, _ := get("/v1/cases/not-a-uuid"); status != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", status)
	}
	if status, _ := get("/v1/cases/" + uuid.NewString()); status != http.StatusNotFound {
		t.Errorf("unknown id: %d, want 404", status)
	}
}

// A log line written while handling a traced request carries the request
// span's trace_id, so an error in the log can be found in Jaeger.
func TestBackofficeErrorLogCarriesTraceID(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	testtrace.Install(t)
	pool := testsupport.Postgres(t)
	var buf syncBuffer
	srv := httptest.NewServer(httpserver.Traced(casework.NewPostgresHandler(pool, logging.New(&buf, "test"), prometheus.NewRegistry())))
	defer srv.Close()
	pool.Close() // authenticating now fails: an internal error that is logged

	parent, root := otel.Tracer("test").Start(context.Background(), "client")
	defer root.End()
	req, err := http.NewRequestWithContext(parent, http.MethodGet, srv.URL+"/v1/cases", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+devusers.Analyst1.Token)
	otel.GetTextMapPropagator().Inject(parent, propagation.HeaderCarrier(req.Header))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["level"] == "ERROR" {
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no error line logged: %q", buf.String())
	}
	if line["trace_id"] != root.SpanContext().TraceID().String() {
		t.Errorf("trace_id = %v, want the request's trace %s", line["trace_id"], root.SpanContext().TraceID())
	}
}

// syncBuffer is a bytes.Buffer safe for the server goroutine to write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
