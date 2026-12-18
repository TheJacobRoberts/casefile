package kafka_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// run starts Consume and stops it, failing the test on an error, at cleanup.
func run(t *testing.T, brokers []string, group, topic string, h kafka.Handler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- kafka.Consume(ctx, logging.New(io.Discard, "test"), brokers, group, topic, h) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("consume: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
	t.Fatalf("timed out waiting for %s", what)
}

// produce writes n records to each of the first partitions partitions of topic.
func produce(t *testing.T, brokers []string, topic string, partitions int32, n int) {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	for p := range partitions {
		for i := range n {
			res := cl.ProduceSync(context.Background(), &kgo.Record{Topic: topic, Partition: p, Value: []byte(fmt.Sprintf("p%d-%d", p, i))})
			if err := res.FirstErr(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A handler that fails is retried on the same record, nothing is skipped, and
// the offset is committed only once the handler has succeeded.
func TestConsumeRetriesInPlaceAndCommitsAfterSuccess(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	const failures = 3
	topic, group := testsupport.Topic("retry.events"), testsupport.Group("retry-group")
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	if err := kafka.EnsureTopic(ctx, brokers, topic, 1); err != nil {
		t.Fatal(err)
	}
	produce(t, brokers, topic, 1, 3)
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)

	var mu sync.Mutex
	var attempts []int64   // offset of every handler call, in order
	var commitSeen []int64 // committed count observed at each call
	failed := 0
	h := func(ctx context.Context, rec *kgo.Record) error {
		committed, err := adm.Committed(ctx, group, topic)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		attempts = append(attempts, rec.Offset)
		commitSeen = append(commitSeen, committed)
		if rec.Offset == 1 && failed < failures {
			failed++
			return errors.New("transient failure")
		}
		return nil
	}
	run(t, brokers, group, topic, h)

	eventually(t, "all three records committed", func() bool {
		n, err := adm.Committed(ctx, group, topic)
		return err == nil && n == 3
	})
	mu.Lock()
	defer mu.Unlock()
	if want := []int64{0, 1, 1, 1, 1, 2}; !reflect.DeepEqual(attempts, want) {
		t.Errorf("handler saw offsets %v, want %v (retry in place, nothing skipped)", attempts, want)
	}
	// Every call for offset k happens with exactly k records committed: the
	// failing record's commit never landed early, and the previous one had.
	for i, off := range attempts {
		if commitSeen[i] != off {
			t.Errorf("call %d for offset %d saw %d committed, want %d", i, off, commitSeen[i], off)
		}
	}
}

// When a rebalance takes a partition from a consumer whose record is stuck in
// the retry loop, that consumer must stop retrying and must not commit it, or it
// would rewind the new owner's committed offset.
func TestConsumeDoesNotCommitRevokedPartition(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	const perPartition = 2
	topic, group := testsupport.Topic("rebalance.events"), testsupport.Group("rebalance-group")
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	if err := kafka.EnsureTopic(ctx, brokers, topic, 2); err != nil {
		t.Fatal(err)
	}
	produce(t, brokers, topic, 2, perPartition)
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)

	type pos struct {
		p int32
		o int64
	}
	var (
		mu         sync.Mutex
		gateOpen   atomic.Bool
		aAttempts  atomic.Int64
		aHandled         = map[pos]bool{}
		bHandled         = map[pos]bool{}
		bPartition int32 = -1
	)
	// A handles partition 0 normally but fails partition 1 until the gate
	// opens, so it is stuck retrying a partition the new member will take.
	const stuckPartition = 1
	a := func(_ context.Context, rec *kgo.Record) error {
		mu.Lock()
		defer mu.Unlock()
		if rec.Partition == stuckPartition && !gateOpen.Load() {
			aAttempts.Add(1)
			return errors.New("stuck")
		}
		aHandled[pos{rec.Partition, rec.Offset}] = true
		return nil
	}
	b := func(_ context.Context, rec *kgo.Record) error {
		mu.Lock()
		defer mu.Unlock()
		bPartition = rec.Partition
		bHandled[pos{rec.Partition, rec.Offset}] = true
		return nil
	}
	run(t, brokers, group, topic, a)
	eventually(t, "A stuck retrying a record", func() bool { return aAttempts.Load() >= 2 })

	run(t, brokers, group, topic, b)
	eventually(t, "B to own a partition and commit all its records", func() bool {
		mu.Lock()
		got := len(bHandled)
		mu.Unlock()
		n, err := adm.Committed(ctx, group, topic)
		return got == perPartition && err == nil && n >= perPartition
	})
	mu.Lock()
	if bPartition != stuckPartition {
		mu.Unlock()
		t.Fatalf("the assignor gave B partition %d, not A's stuck partition %d; the revoke path was not exercised (the test's assumption about the assignor no longer holds)", bPartition, stuckPartition)
	}
	mu.Unlock()

	// Let A's handler succeed. If its stuck record's partition was revoked, a
	// buggy consumer would now commit that partition's first offset and rewind B.
	gateOpen.Store(true)
	// A fresh record on A's own partition is only reached after A is done with
	// the stuck record, so handling it is the signal to assert on.
	produce(t, brokers, topic, 1, 1)
	eventually(t, "A to move past the stuck record", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return aHandled[pos{0, perPartition}]
	})
	eventually(t, "every record committed", func() bool {
		n, err := adm.Committed(ctx, group, topic)
		return err == nil && n == 2*perPartition+1
	})
	mu.Lock()
	defer mu.Unlock()
	for k := range aHandled {
		if k.p == stuckPartition {
			t.Errorf("A handled %+v after its partition was revoked", k)
		}
	}
}

func TestEnsureTopicsCreatesAndIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	a, b := testsupport.Topic("ensure.a"), testsupport.Topic("ensure.b")
	for range 2 {
		if err := kafka.EnsureTopics(context.Background(), logging.New(io.Discard, "test"), brokers, 2, a, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, topic := range []string{a, b} {
		// A topic that exists reports end offsets (0 records) without error.
		if _, err := kafka.EndOffsets(context.Background(), brokers, topic); err != nil {
			t.Errorf("topic %s: %v", topic, err)
		}
	}
}

func TestEnsureTopicsStopsWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	// Nothing listens here, so the call can only end by its context.
	// checks:fixed-name-ok: the broker address is unreachable, so no topic is created.
	err := kafka.EnsureTopics(ctx, logging.New(io.Discard, "test"), []string{"127.0.0.1:1"}, 1, "t")
	if err == nil {
		t.Fatal("expected an error")
	}
}
