package audit_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func get(t *testing.T, base, query string, as devusers.User) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/v1/audit/log?"+query, nil) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	if as.Token != "" {
		req.Header.Set("Authorization", "Bearer "+as.Token)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // test URL
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// Rows that share one timestamp (inserted here with an explicit at, as the
// owner, which is the worst case for ordering) are paged without gaps or
// duplicates, in id order within the tie, across several limits.
func TestPaginationIsStableWhenRowsShareATimestamp(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	app, owner := testsupport.PostgresWithOwner(t)
	ctx := context.Background()
	srv := httptest.NewServer(audit.NewPostgresHandler(app, logging.New(io.Discard, "test")))
	t.Cleanup(srv.Close)

	same := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	const n = 23
	for i := range n {
		at := same
		if i >= 15 { // a later group, so ties are not the whole table
			at = same.Add(time.Second)
		}
		if _, err := owner.Exec(ctx, `INSERT INTO audit_log (tenant_id, actor, actor_kind, action, target, at)
			VALUES ('northwind-pay', 'analyst-1', 'human', 'case.commented', 'case:x', $1)`, at); err != nil {
			t.Fatal(err)
		}
	}

	var wantIDs []int64
	status, b := get(t, srv.URL, "limit=500", devusers.Lead)
	var full audit.Page
	if status != 200 || json.Unmarshal(b, &full) != nil || len(full.Entries) != n {
		t.Fatalf("full: %d %s", status, b)
	}
	for _, e := range full.Entries {
		wantIDs = append(wantIDs, e.ID)
	}
	for i := 1; i < len(full.Entries); i++ {
		a, c := full.Entries[i-1], full.Entries[i]
		if c.At.Before(a.At) || (c.At.Equal(a.At) && c.ID <= a.ID) {
			t.Fatalf("not in (at, id) order at %d: %v/%d then %v/%d", i, a.At, a.ID, c.At, c.ID)
		}
	}
	for _, limit := range []int{1, 2, 5, 7, 22, 23, 24} {
		var got []int64
		cursor := ""
		for pages := 0; ; pages++ {
			if pages > n+1 {
				t.Fatalf("limit %d: paging does not end", limit)
			}
			status, b := get(t, srv.URL, "limit="+strconv.Itoa(limit)+"&cursor="+cursor, devusers.Lead)
			var p audit.Page
			if status != 200 || json.Unmarshal(b, &p) != nil {
				t.Fatalf("limit %d: %d %s", limit, status, b)
			}
			for _, e := range p.Entries {
				got = append(got, e.ID)
			}
			if p.Next == "" {
				break
			}
			if len(p.Entries) != limit {
				t.Fatalf("limit %d: a non-final page has %d rows", limit, len(p.Entries))
			}
			cursor = p.Next
		}
		if len(got) != len(wantIDs) {
			t.Fatalf("limit %d: %d rows, want %d (%v)", limit, len(got), len(wantIDs), got)
		}
		for i := range got {
			if got[i] != wantIDs[i] {
				t.Fatalf("limit %d: row %d is id %d, want %d", limit, i, got[i], wantIDs[i])
			}
		}
	}

	// A time range cuts the tie groups cleanly: from is inclusive, to exclusive.
	q := "from=" + same.Add(time.Second).Format(time.RFC3339Nano)
	if _, b := get(t, srv.URL, q, devusers.Lead); strings.Count(string(b), `"action"`) != n-15 {
		t.Errorf("from second group: %s", b)
	}
	q = "to=" + same.Add(time.Second).Format(time.RFC3339Nano)
	if _, b := get(t, srv.URL, q, devusers.Lead); strings.Count(string(b), `"action"`) != 15 {
		t.Errorf("to second group: %s", b)
	}
}

func TestQueryValidationAndLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	app := testsupport.Postgres(t)
	srv := httptest.NewServer(audit.NewPostgresHandler(app, logging.New(io.Discard, "test")))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		query string
		want  int
	}{
		{"case_id=nope", 400},
		{"from=yesterday", 400},
		{"to=2026-01-01", 400},
		{"from=2026-02-01T00:00:00Z&to=2026-01-01T00:00:00Z", 400},
		{"limit=0", 400},
		{"limit=abc", 400},
		{"cursor=not-a-cursor", 400},
		{"limit=100000", 200}, // clamped, not refused
		{"", 200},
	} {
		if status, b := get(t, srv.URL, tc.query, devusers.Lead); status != tc.want {
			t.Errorf("%q: %d %s, want %d", tc.query, status, b, tc.want)
		}
	}
	// Every non-reader role is refused; no token is 401; a bad token is 401.
	for _, u := range []devusers.User{devusers.Analyst1, devusers.Analyst2} {
		if status, _ := get(t, srv.URL, "", u); status != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", u.ID, status)
		}
	}
	if status, _ := get(t, srv.URL, "", devusers.User{}); status != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", status)
	}
	if status, _ := get(t, srv.URL, "", devusers.User{Token: "wrong"}); status != http.StatusUnauthorized {
		t.Errorf("bad token: %d, want 401", status)
	}
	// Two denials were recorded (and are visible to a lead); the 401s were not.
	_, b := get(t, srv.URL, "actor=analyst-1", devusers.Lead)
	if strings.Count(string(b), "permission.denied") != 1 {
		t.Errorf("analyst-1 denials = %s", b)
	}
}

// A non-positive limit must not panic the store; it falls back to the default.
func TestStoreQueryClampsNonPositiveLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	store := audit.NewStore(testsupport.Postgres(t))
	for _, limit := range []int{0, -1, 100000} {
		if _, err := store.Query(context.Background(), audit.Filter{}, "", limit); err != nil {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}
