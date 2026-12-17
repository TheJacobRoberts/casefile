package kafka_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func runBatched(t *testing.T, brokers []string, group, topic string, h kafka.Handler, opts ...kafka.Option) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- kafka.Consume(ctx, logging.New(io.Discard, "test"), brokers, group, topic, h, opts...)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("consume: %v", err)
		}
	})
}

// With batched commits an offset is still committed only after its handler (and
// every earlier one) succeeded: when the handler is called for offset k, the
// committed offset is at most k, including while record 150 fails and is retried.
// All records end up committed, and with far fewer commits than records.
func TestBatchedCommitsNeverRunAheadOfTheHandler(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	const total, failAt, failures = 300, 150, 3
	topic, group := testsupport.Topic("batch.events"), testsupport.Group("batch-group")
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	if err := kafka.EnsureTopic(ctx, brokers, topic, 1); err != nil {
		t.Fatal(err)
	}
	produce(t, brokers, topic, 1, total)
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)

	var mu sync.Mutex
	distinct := map[int64]bool{}
	failed := 0
	h := func(ctx context.Context, rec *kgo.Record) error {
		committed, err := adm.Committed(ctx, group, topic)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		distinct[committed] = true
		if committed > rec.Offset {
			t.Errorf("handler called for offset %d with %d already committed", rec.Offset, committed)
		}
		if rec.Offset == failAt && failed < failures {
			failed++
			return errors.New("transient failure")
		}
		return nil
	}
	runBatched(t, brokers, group, topic, h, kafka.WithBatchedCommits(100))

	eventually(t, "all records committed", func() bool {
		n, err := adm.Committed(ctx, group, topic)
		return err == nil && n == total
	})
	mu.Lock()
	defer mu.Unlock()
	if failed != failures {
		t.Errorf("record %d failed %d times, want %d (retried in place)", failAt, failed, failures)
	}
	// Per-record commits would show about total distinct values.
	if len(distinct) > total/10 {
		t.Errorf("saw %d distinct committed offsets for %d records; commits were not batched", len(distinct), total)
	}
}

// A dead-lettered record is committed straight away under batching, not left
// to the end of the fetch: while the record behind it is still being handled,
// the poison record and the one before it are already committed.
func TestBatchedCommitsFlushAfterADeadLetter(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	f := newFixture(t)
	produceRecords(t, f.brokers,
		&kgo.Record{Topic: f.topic, Value: []byte("ok-0")},
		&kgo.Record{Topic: f.topic, Value: []byte("poison")},
		&kgo.Record{Topic: f.topic, Value: []byte("ok-2")},
	)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reached := make(chan struct{})
	var once sync.Once
	runBatched(t, f.brokers, f.group, f.topic, func(ctx context.Context, rec *kgo.Record) error {
		switch rec.Offset {
		case 1:
			return kafka.Poison("bad record")
		case 2:
			once.Do(func() { close(reached) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return nil
	}, kafka.WithDeadLetterTopic(f.dlq), kafka.WithBatchedCommits(1000))
	<-reached
	eventually(t, "the dead-lettered record committed while the next is in flight", func() bool { return f.committed(t) == 2 })
}

// Fewer records than the batch size, spread over several partitions, are still
// committed once the consumer goes idle: the batch is flushed at the end of the
// fetch, not only when it fills.
func TestBatchedCommitsFlushWhenIdle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	const partitions, perPartition = 3, 7
	topic, group := testsupport.Topic("batch.idle"), testsupport.Group("batch-idle")
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	if err := kafka.EnsureTopic(ctx, brokers, topic, partitions); err != nil {
		t.Fatal(err)
	}
	produce(t, brokers, topic, partitions, perPartition)
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)
	var handled atomic.Int64
	runBatched(t, brokers, group, topic, func(context.Context, *kgo.Record) error { handled.Add(1); return nil }, kafka.WithBatchedCommits(1000))

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if n, err := adm.Committed(ctx, group, topic); err == nil && n == partitions*perPartition {
			return
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
	n, _ := adm.Committed(ctx, group, topic)
	t.Fatalf("after 5s idle: %d records handled, %d committed, want %d (the tail of a batch was not flushed)", handled.Load(), n, partitions*perPartition)
}

// A graceful stop commits what was already processed even though the next
// record is still in flight, so a clean restart redelivers nothing processed.
func TestBatchedCommitsFlushOnGracefulShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	topic, group := testsupport.Topic("batch.stop"), testsupport.Group("batch-stop")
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

	cctx, cancel := context.WithCancel(ctx)
	reached := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- kafka.Consume(cctx, logging.New(io.Discard, "test"), brokers, group, topic, func(hctx context.Context, rec *kgo.Record) error {
			if rec.Offset == 2 {
				close(reached)
				<-hctx.Done()
				return hctx.Err()
			}
			return nil
		}, kafka.WithBatchedCommits(1000))
	}()
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("handler never reached the third record")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("consume: %v", err)
	}
	if n, err := adm.Committed(ctx, group, topic); err != nil || n != 2 {
		t.Errorf("committed %d after a graceful stop (err %v), want 2", n, err)
	}
}

// A consumer stuck in a handler (one that ignores its context) while its
// partition is revoked has a processed but uncommitted record. The new owner
// commits further; when the old consumer is released it must not commit, or it
// would rewind the new owner. At the revoke itself the old consumer's processed
// record is committed, so the new owner starts after it.
func TestBatchedCommitsDoNotRewindNewOwnerAfterRevoke(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	const stuckPartition, total = 1, 3
	topic, group := testsupport.Topic("batch.revoke"), testsupport.Group("batch-revoke")
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	if err := kafka.EnsureTopic(ctx, brokers, topic, 2); err != nil {
		t.Fatal(err)
	}
	// Records only on the partition that will move.
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	for i := range total {
		if err := cl.ProduceSync(ctx, &kgo.Record{Topic: topic, Partition: stuckPartition, Value: []byte{byte(i)}}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	adm, err := kafka.NewAdmin(brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)

	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	var aBlocked atomic.Bool
	a := func(_ context.Context, rec *kgo.Record) error {
		if rec.Partition == stuckPartition && rec.Offset == 1 {
			aBlocked.Store(true)
			<-release // ignores the lease context on purpose
		}
		return nil
	}
	var bHandled atomic.Int64
	var bPartition atomic.Int32
	bPartition.Store(-1)
	b := func(_ context.Context, rec *kgo.Record) error {
		bPartition.Store(rec.Partition)
		bHandled.Add(1)
		return nil
	}
	runBatched(t, brokers, group, topic, a, kafka.WithBatchedCommits(100))
	eventually(t, "A blocked on its second record", aBlocked.Load)

	runBatched(t, brokers, group, topic, b, kafka.WithBatchedCommits(1))
	eventually(t, "B to own the partition and commit everything", func() bool {
		n, err := adm.Committed(ctx, group, topic)
		return err == nil && n == total && bHandled.Load() >= 1
	})
	if got := bPartition.Load(); got != stuckPartition {
		t.Fatalf("the assignor gave B partition %d, not A's blocked partition %d; the revoke path was not exercised", got, stuckPartition)
	}
	if bHandled.Load() > total-1 {
		t.Errorf("B handled %d records; A's processed record should have been committed at the revoke, leaving at most %d", bHandled.Load(), total-1)
	}

	releaseOnce.Do(func() { close(release) })
	// A finishes its handler, then flushes. Watch the committed offset for a
	// while: it must stay at the new owner's value.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if n, err := adm.Committed(ctx, group, topic); err == nil && n != total {
			t.Fatalf("committed offset moved to %d after the old owner was released; want it to stay at %d", n, total)
		}
		time.Sleep(100 * time.Millisecond) //nolint:forbidigo // poll interval of a quiet window that asserts on every poll
	}
}
