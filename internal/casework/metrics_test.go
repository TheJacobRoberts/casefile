package casework_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// Requests, decisions and closes move the casework counters, a refused request
// does not, and the open-cases gauge follows the database.
func TestCaseworkMetricsMove(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	pool := testsupport.Postgres(t)
	log := logging.New(io.Discard, "test")
	reg := prometheus.NewRegistry()
	srv := httptest.NewServer(casework.NewPostgresHandler(pool, log, reg))
	defer srv.Close()
	q := sqlc.New(pool)
	id := openCase(t, q, "acc-metrics")
	openCase(t, q, "acc-metrics-2")

	val := func(name string, labels map[string]string) float64 {
		t.Helper()
		return testsupport.MetricValue(t, reg, name, labels)
	}
	if got := val("casework_open_cases", map[string]string{"rule": "card_testing"}); got != 2 {
		t.Errorf("open card_testing cases = %v, want 2", got)
	}
	if got := val("casework_open_cases", map[string]string{"rule": "device_sharing"}); got != 0 {
		t.Errorf("open device_sharing cases = %v, want 0 (present, zero)", got)
	}

	decide := func(verb, actionID string, as devusers.User) int {
		status, _ := call(t, http.MethodPost, srv.URL+"/v1/actions/"+actionID+"/"+verb, as.Token, `{"reason":"because"}`)
		return status
	}
	freeze := func(kind string) string {
		status, body := call(t, http.MethodPost, srv.URL+"/v1/cases/"+id+"/actions", devusers.Analyst1.Token, `{"kind":"`+kind+`"}`)
		if status != http.StatusCreated {
			t.Fatalf("request %s: %d %s", kind, status, body)
		}
		var a casework.Action
		_ = json.Unmarshal([]byte(body), &a)
		return a.ID
	}
	a1 := freeze("freeze")
	if got := decide("approve", a1, devusers.Analyst1); got != http.StatusForbidden {
		t.Fatalf("analyst approve = %d, want 403", got)
	}
	if got := val("casework_actions_total", map[string]string{"kind": "freeze", "outcome": "approved"}); got != 0 {
		t.Errorf("approved after a refusal = %v, want 0", got)
	}
	if got := decide("approve", a1, devusers.Lead); got != http.StatusOK {
		t.Fatalf("lead approve = %d", got)
	}
	a2 := freeze("unfreeze")
	if got := decide("reject", a2, devusers.Lead); got != http.StatusOK {
		t.Fatalf("lead reject = %d", got)
	}
	status, body := call(t, http.MethodPost, srv.URL+"/v1/cases/"+id+"/close", devusers.Analyst1.Token, `{"resolution":"fraud"}`)
	if status != http.StatusOK {
		t.Fatalf("close: %d %s", status, body)
	}

	for _, c := range []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"casework_actions_total", map[string]string{"kind": "freeze", "outcome": "requested"}, 1},
		{"casework_actions_total", map[string]string{"kind": "freeze", "outcome": "approved"}, 1},
		{"casework_actions_total", map[string]string{"kind": "freeze", "outcome": "executed"}, 1},
		{"casework_actions_total", map[string]string{"kind": "unfreeze", "outcome": "requested"}, 1},
		{"casework_actions_total", map[string]string{"kind": "unfreeze", "outcome": "rejected"}, 1},
		{"casework_actions_total", map[string]string{"kind": "unfreeze", "outcome": "executed"}, 0},
		{"casework_cases_closed_total", map[string]string{"resolution": "fraud"}, 1},
		{"casework_cases_closed_total", map[string]string{"resolution": "legitimate"}, 0},
		{"casework_case_resolution_seconds", map[string]string{"resolution": "fraud"}, 1},
		{"casework_open_cases", map[string]string{"rule": "card_testing"}, 1},
	} {
		if got := val(c.name, c.labels); got != c.want {
			t.Errorf("%s%v = %v, want %v", c.name, c.labels, got, c.want)
		}
	}
}
