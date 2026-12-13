package scoring_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	casesv1 "github.com/TheJacobRoberts/casefile/gen/northwind/cases/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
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
	const tn, acc, rule = tenant.NorthwindPay, "acc-1", rules.CardTestingName
	t0 := time.Now()

	record := func(eventID string, at time.Time, score int) bool {
		t.Helper()
		applied, _, err := cases.RecordEvent(ctx, tn, acc, eventID, at, []scoring.RuleHit{{Rule: rule, Score: score}})
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	below := func(eventID string, at time.Time) bool {
		t.Helper()
		applied, _, err := cases.RecordEvent(ctx, tn, acc, eventID, at, nil)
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

// Several rules firing on one event are written in the same transaction as the
// single claim, and a redelivery changes none of them.
func TestRecordEventWritesEveryHitUnderOneClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	pool := testsupport.Postgres(t)
	cases := scoring.NewPostgresCases(pool, 24*time.Hour)
	q := sqlc.New(pool)
	const tn, acc = tenant.NorthwindPay, "acc-multi"
	t0 := time.Now()
	hits := []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 60}, {Rule: rules.DeviceSharingName, Score: 70}, {Rule: rules.VelocityBurstName, Score: 80}}

	applied, _, err := cases.RecordEvent(ctx, tn, acc, "m1", t0, hits)
	if err != nil || !applied {
		t.Fatalf("first delivery: applied=%v err=%v", applied, err)
	}
	list := func() map[string]sqlc.Case {
		rows, err := q.ListCases(ctx, sqlc.ListCasesParams{TenantID: tn, MaxRows: 10})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]sqlc.Case{}
		for _, r := range rows {
			m[r.Rule] = r
		}
		return m
	}
	before := list()
	if len(before) != 3 || before[rules.DeviceSharingName].Score != 70 || before[rules.VelocityBurstName].Score != 80 {
		t.Fatalf("cases = %+v, want one per rule", before)
	}

	higher := []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 99}, {Rule: rules.DeviceSharingName, Score: 99}, {Rule: rules.VelocityBurstName, Score: 99}}
	if applied, _, err := cases.RecordEvent(ctx, tn, acc, "m1", t0.Add(time.Second), higher); err != nil || applied {
		t.Fatalf("redelivery: applied=%v err=%v, want skipped", applied, err)
	}
	for rule, c := range list() {
		if c.Score != before[rule].Score || !c.UpdatedAt.Time.Equal(before[rule].UpdatedAt.Time) {
			t.Errorf("%s case touched by redelivery: %+v -> %+v", rule, before[rule], c)
		}
	}

	// A failing write rolls back the claim, so the redelivery decides it then.
	bad := []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 60}, {Rule: rules.VelocityBurstName, Score: 500}}
	if _, _, err := cases.RecordEvent(ctx, tn, "acc-bad", "m2", t0, bad); err == nil {
		t.Fatal("score out of range accepted")
	}
	if applied, _, err := cases.RecordEvent(ctx, tn, "acc-bad", "m2", t0, bad[:1]); err != nil || !applied {
		t.Fatalf("retry after rollback: applied=%v err=%v, want applied", applied, err)
	}
}

// A hit that opens a case writes one case-created outbox row, keyed by the case
// ID, in the same transaction. A hit absorbed into the open case writes none, and
// neither does a redelivered event or a transaction that rolls back.
func TestRecordEventWritesCaseCreatedOutboxRowOnlyWhenACaseOpens(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	pool := testsupport.Postgres(t)
	cases := scoring.NewPostgresCases(pool, 24*time.Hour)
	q := sqlc.New(pool)
	const tn, acc = tenant.NorthwindPay, "acc-outbox"
	t0 := time.Now()
	rows := func() []sqlc.Outbox {
		t.Helper()
		r, err := q.ListUnpublishedOutbox(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	applied, res, err := cases.RecordEvent(ctx, tn, acc, "o1", t0, []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 60}, {Rule: rules.DeviceSharingName, Score: 70}})
	if err != nil || !applied || len(res) != 2 || !res[0].Opened || !res[1].Opened || res[0].Rule != rules.CardTestingName || res[0].CaseID == res[1].CaseID {
		t.Fatalf("first delivery: applied=%v res=%+v err=%v, want two opened results", applied, res, err)
	}
	got := rows()
	if len(got) != 2 {
		t.Fatalf("outbox rows = %d, want one per opened case", len(got))
	}
	for i, row := range got {
		var ev casesv1.CaseEvent
		if err := proto.Unmarshal(row.Payload, &ev); err != nil {
			t.Fatal(err)
		}
		if row.Topic != "cases.events" || row.Key != res[i].CaseID || row.TenantID != tn {
			t.Errorf("row %d = topic %q key %q tenant %q, want cases.events keyed by case %s", i, row.Topic, row.Key, row.TenantID, res[i].CaseID)
		}
		if ev.GetType() != casesv1.CaseEvent_TYPE_CASE_CREATED || ev.GetCaseId() != res[i].CaseID || ev.GetAccountId() != acc ||
			ev.GetRule() != res[i].Rule || ev.GetTenantId() != tn || ev.GetOccurredAt() == nil || ev.GetScore() != int32(60+10*i) {
			t.Errorf("payload %d = %v", i, &ev)
		}
	}

	// Redelivery of the same event: nothing new.
	if applied, res, err := cases.RecordEvent(ctx, tn, acc, "o1", t0.Add(time.Second), []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 90}}); err != nil || applied || res != nil {
		t.Fatalf("redelivery: applied=%v res=%v err=%v", applied, res, err)
	}
	// A new event whose hit is absorbed into the open case: reported, not announced.
	applied, res, err = cases.RecordEvent(ctx, tn, acc, "o2", t0, []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 65}})
	if err != nil || !applied || len(res) != 1 || res[0].Opened || res[0].CaseID != got[0].Key {
		t.Fatalf("absorbed hit: applied=%v res=%+v err=%v, want the first case, not opened", applied, res, err)
	}
	if n := len(rows()); n != 2 {
		t.Fatalf("outbox rows = %d after a redelivery and an absorbed hit, want still 2", n)
	}

	// A failing write rolls back the cases and their outbox rows together.
	bad := []scoring.RuleHit{{Rule: rules.CardTestingName, Score: 60}, {Rule: rules.VelocityBurstName, Score: 500}}
	if _, _, err := cases.RecordEvent(ctx, tn, "acc-rollback", "o3", t0, bad); err == nil {
		t.Fatal("score out of range accepted")
	}
	if n := len(rows()); n != 2 {
		t.Fatalf("outbox rows = %d after a rolled-back transaction, want still 2", n)
	}
}

// The scorer writes the timeline in its claim transaction: "created" and
// "rule_hit" for the opening hit, "rule_hit" for an absorbed one, nothing for a
// duplicate, and a new case after a close starts its own timeline.
func TestRecordEventWritesTimeline(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	pool := testsupport.Postgres(t)
	cases := scoring.NewPostgresCases(pool, 24*time.Hour)
	q := sqlc.New(pool)
	const tn, acc, rule = tenant.NorthwindPay, "acc-tl", rules.CardTestingName
	t0 := time.Now()
	hit := func(event string, score int) []scoring.HitResult {
		t.Helper()
		_, res, err := cases.RecordEvent(ctx, tn, acc, event, t0, []scoring.RuleHit{{Rule: rule, Score: score}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	types := func(caseID string) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT type FROM case_events WHERE case_id = $1 ORDER BY id`, caseID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	join := func(s []string) string { return strings.Join(s, ",") }

	first := hit("t1", 60)[0]
	if got := join(types(first.CaseID)); got != "created,rule_hit" {
		t.Fatalf("after the opening hit: %s", got)
	}
	hit("t2", 65)
	hit("t1", 60) // duplicate claim
	if got := join(types(first.CaseID)); got != "created,rule_hit,rule_hit" {
		t.Fatalf("after an absorbed hit and a duplicate: %s", got)
	}
	var payload string
	if err := pool.QueryRow(ctx, `SELECT payload::text FROM case_events WHERE case_id = $1 AND type = 'rule_hit' ORDER BY id DESC LIMIT 1`, first.CaseID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"event_id": "t2"`) || !strings.Contains(payload, `"score": 65`) {
		t.Errorf("rule_hit payload = %s", payload)
	}

	res := "fraud"
	if _, err := q.CloseCase(ctx, sqlc.CloseCaseParams{TenantID: tn, ID: uuid.MustParse(first.CaseID), Resolution: &res}); err != nil {
		t.Fatal(err)
	}
	second := hit("t3", 60)[0]
	if second.CaseID == first.CaseID || !second.Opened {
		t.Fatalf("hit after close = %+v, want a new case", second)
	}
	if got := join(types(second.CaseID)); got != "created,rule_hit" {
		t.Errorf("new case timeline: %s", got)
	}
}

// The scorer audits as a system actor in its claim transaction: case.opened for
// an opening hit, case.hit_absorbed for an absorbed one, nothing for a duplicate
// claim, and nothing at all when the transaction rolls back.
func TestRecordEventWritesAuditEntries(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	ctx := context.Background()
	pool := testsupport.Postgres(t)
	cases := scoring.NewPostgresCases(pool, 24*time.Hour)
	const tn, acc, rule = tenant.NorthwindPay, "acc-audit", rules.CardTestingName
	t0 := time.Now()
	type row struct {
		Actor, Kind, Action, Target, Account, After string
		CaseID                                      string
	}
	rows := func() []row {
		t.Helper()
		rs, err := pool.Query(ctx, `SELECT actor, actor_kind, action, target, coalesce(account_id, ''), coalesce(case_id::text, ''), coalesce(after::text, '') FROM audit_log ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		var out []row
		for rs.Next() {
			var r row
			if err := rs.Scan(&r.Actor, &r.Kind, &r.Action, &r.Target, &r.Account, &r.CaseID, &r.After); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	hit := func(event string, score int) []scoring.HitResult {
		t.Helper()
		_, res, err := cases.RecordEvent(ctx, tn, acc, event, t0, []scoring.RuleHit{{Rule: rule, Score: score}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	first := hit("a1", 60)[0]
	got := rows()
	if len(got) != 1 {
		t.Fatalf("after open: %+v", got)
	}
	r := got[0]
	if r.Actor != "scorer" || r.Kind != "system" || r.Action != "case.opened" || r.Target != "case:"+first.CaseID ||
		r.CaseID != first.CaseID || r.Account != acc ||
		!strings.Contains(r.After, `"a1"`) || !strings.Contains(r.After, `"card_testing"`) || !strings.Contains(r.After, `60`) {
		t.Errorf("open entry = %+v", r)
	}

	hit("a2", 65)
	got = rows()
	if len(got) != 2 || got[1].Action != "case.hit_absorbed" || got[1].Kind != "system" || got[1].CaseID != first.CaseID ||
		!strings.Contains(got[1].After, `"a2"`) || !strings.Contains(got[1].After, `65`) {
		t.Fatalf("after absorb: %+v", got)
	}

	hit("a2", 99) // duplicate claim
	if n := len(rows()); n != 2 {
		t.Fatalf("duplicate wrote audit rows: %d, want 2", n)
	}

	// A failing second hit rolls back the first hit's audit entry too.
	bad := []scoring.RuleHit{{Rule: rules.DeviceSharingName, Score: 60}, {Rule: rules.VelocityBurstName, Score: 500}}
	if _, _, err := cases.RecordEvent(ctx, tn, "acc-audit-rollback", "a3", t0, bad); err == nil {
		t.Fatal("score out of range accepted")
	}
	if n := len(rows()); n != 2 {
		t.Fatalf("rollback left audit rows: %d, want 2", n)
	}
}
