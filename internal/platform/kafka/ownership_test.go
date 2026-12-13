package kafka

import (
	"context"
	"errors"
	"testing"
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
