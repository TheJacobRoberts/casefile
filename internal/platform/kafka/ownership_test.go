package kafka

import (
	"context"
	"errors"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
)

func TestOwnershipNeverCommitsAfterRevoke(t *testing.T) {
	o := newOwnership()
	o.assign(context.Background(), map[string][]int32{"t": {0, 1}})
	l0, l1 := o.lease("t", 0), o.lease("t", 1)
	if l0 == nil || l1 == nil {
		t.Fatal("assigned partitions have no lease")
	}

	commits := 0
	commit := func() error { commits++; return nil }
	if ok, err := o.commitIfOwned(l0, commit); !ok || err != nil || commits != 1 {
		t.Fatalf("owned commit: ok=%v err=%v commits=%d", ok, err, commits)
	}

	o.revoke(map[string][]int32{"t": {0}})
	if l0.ctx.Err() == nil {
		t.Error("revoked lease context not cancelled")
	}
	if o.lease("t", 0) != nil {
		t.Error("revoked partition still has a lease")
	}
	if ok, _ := o.commitIfOwned(l0, commit); ok || commits != 1 {
		t.Errorf("committed after revoke: ok=%v commits=%d", ok, commits)
	}
	if l1.ctx.Err() != nil {
		t.Error("revoking partition 0 cancelled partition 1")
	}

	// A re-assigned partition gets a fresh lease; the stale one stays dead.
	o.assign(context.Background(), map[string][]int32{"t": {0}})
	if o.lease("t", 0) == l0 || o.lease("t", 0).ctx.Err() != nil {
		t.Error("reassigned partition did not get a fresh live lease")
	}
	if ok, _ := o.commitIfOwned(l0, commit); ok {
		t.Error("stale lease committed after reassignment")
	}

	wantErr := errors.New("boom")
	if ok, err := o.commitIfOwned(l1, func() error { return wantErr }); !ok || !errors.Is(err, wantErr) {
		t.Errorf("commit error not returned: ok=%v err=%v", ok, err)
	}
}

func TestOwnershipLeasesEndWithParentContext(t *testing.T) {
	o := newOwnership()
	ctx, cancel := context.WithCancel(context.Background())
	o.assign(ctx, map[string][]int32{"t": {0}})
	l := o.lease("t", 0)
	cancel()
	if l.ctx.Err() == nil {
		t.Error("lease outlived the consumer context")
	}
}

// A batched commit is refused for a partition that was lost or revoked and for
// a stale lease that assign replaced, but still made when only the consumer
// stops (a graceful stop flushes).
func TestCommitUnlessRevokedRefusesLostAndReplacedLeasesOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	o := newOwnership()
	o.assign(ctx, map[string][]int32{"t": {0, 1, 2}})
	l0, l1, l2 := o.lease("t", 0), o.lease("t", 1), o.lease("t", 2)

	o.revoke(map[string][]int32{"t": {0}}) // what OnPartitionsLost does
	o.assign(ctx, map[string][]int32{"t": {2}})
	if o.lease("t", 2) == l2 {
		t.Fatal("assign did not replace t/2's lease")
	}
	cancel() // graceful stop

	commits := 0
	commit := func() error { commits++; return nil }
	if ok, _ := o.commitUnlessRevoked(l0, commit); ok {
		t.Error("committed a lost partition")
	}
	if ok, _ := o.commitUnlessRevoked(l2, commit); ok {
		t.Error("committed under a lease that assign replaced")
	}
	if commits != 0 {
		t.Fatalf("%d commits for revoked leases", commits)
	}
	if ok, err := o.commitUnlessRevoked(l1, commit); !ok || err != nil || commits != 1 {
		t.Errorf("graceful stop did not commit t/1: ok=%v err=%v commits=%d", ok, err, commits)
	}
}

// A pending record is only ever committed under the lease it was processed
// under: after a revoke and a re-assign the old record is not visible through
// the new lease.
func TestPendingRecordIsBoundToItsLease(t *testing.T) {
	o := newOwnership()
	o.assign(context.Background(), map[string][]int32{"t": {0}})
	old := o.lease("t", 0)
	p := &pendingCommits{m: map[partition]pendingEntry{}}
	k := partition{"t", 0}
	rec := &kgo.Record{Topic: "t", Offset: 5}
	p.set(k, rec, old)
	if p.get(k, old) != rec {
		t.Fatal("pending record not found under its own lease")
	}
	o.revoke(map[string][]int32{"t": {0}})
	o.assign(context.Background(), map[string][]int32{"t": {0}})
	if p.get(k, o.lease("t", 0)) != nil {
		t.Error("a record from the earlier ownership is visible under the new lease")
	}
}
