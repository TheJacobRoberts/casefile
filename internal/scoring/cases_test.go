package scoring_test

import (
	"context"
	"testing"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

func TestRecordEventDedupesOnSourceEventWithinRetentionOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	pool := testsupport.Postgres(t)
	const retention = 24 * time.Hour
	cases := scoring.NewPostgresCases(pool, retention)
	q := sqlc.New(pool)
	const tn, acc, rule = tenant.NorthwindPay, "acc-1", scoring.CardTestingRule
	t0 := time.Now()

	record := func(eventID string, at time.Time, score int) bool {
		t.Helper()
		applied, err := cases.RecordEvent(ctx, tn, acc, rule, eventID, at, &score)
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	below := func(eventID string, at time.Time) bool {
		t.Helper()
		applied, err := cases.RecordEvent(ctx, tn, acc, rule, eventID, at, nil)
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	list := func() []sqlc.Case {
		t.Helper()
		rows, err := q.ListCases(ctx, sqlc.ListCasesParams{TenantID: tn, MaxRows: 10})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}

	// A below-threshold event is claimed too: redelivering it later, once the
	// count has grown, must not decide the rule again.
	if !below("e0", t0) {
		t.Fatal("first delivery of a below-threshold event not applied")
	}
	if !record("e1", t0, 60) {
		t.Fatal("first delivery not applied")
	}
	if record("e1", t0.Add(time.Second), 90) {
		t.Fatal("redelivery applied")
	}
	rows := list()
	if len(rows) != 1 || rows[0].Score != 60 {
		t.Fatalf("cases = %+v; want one with score 60", rows)
	}

	// Redelivering the below-threshold event while the case is open leaves the
	// case untouched.
	before := rows[0]
	if record("e0", t0.Add(time.Second), 95) {
		t.Fatal("redelivered below-threshold event applied")
	}
	if after := list()[0]; after.Score != before.Score || !after.UpdatedAt.Time.Equal(before.UpdatedAt.Time) {
		t.Fatalf("case touched by redelivery: before %+v after %+v", before, after)
	}

	// Redelivery after the case closed must not open another.
	res := "fraud"
	if _, err := q.CloseCase(ctx, sqlc.CloseCaseParams{TenantID: tn, ID: before.ID, Resolution: &res}); err != nil {
		t.Fatal(err)
	}
	if record("e1", t0, 60) || record("e0", t0, 60) || len(list()) != 1 {
		t.Fatalf("redelivery after close applied; %d cases", len(list()))
	}

	// Within the key's lifetime a copy ingested later is still a duplicate;
	// a copy ingested a full retention later is a reused key, a new payment.
	if record("e1", t0.Add(retention-time.Minute), 60) {
		t.Fatal("copy within retention applied")
	}
	if !record("e1", t0.Add(retention), 60) || len(list()) != 2 {
		t.Fatalf("reused event ID past retention not applied; %d cases", len(list()))
	}
	if record("e1", t0.Add(retention+time.Second), 60) {
		t.Fatal("the refreshed record did not suppress a redelivery")
	}

	// Pruning removes only expired records.
	if _, err := pool.Exec(ctx, `UPDATE processed_events SET processed_at = now() - interval '25 hours' WHERE event_id = 'e0'`); err != nil {
		t.Fatal(err)
	}
	n, err := cases.PruneProcessedEvents(ctx)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want 1", n, err)
	}
	if record("e1", t0.Add(retention), 60) {
		t.Fatal("unexpired record was pruned")
	}
}
