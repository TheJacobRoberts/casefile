package kafka

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

type fakePublisher struct {
	calls atomic.Int64
	fail  func(n int64) error
	got   chan *kgo.Record
}

func (f *fakePublisher) Publish(_ context.Context, rec *kgo.Record) error {
	n := f.calls.Add(1)
	if f.fail != nil {
		if err := f.fail(n); err != nil {
			return err
		}
	}
	if f.got != nil {
		f.got <- rec
	}
	return nil
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func poisonHandler(context.Context, *kgo.Record) error {
	return fmt.Errorf("%w: bad bytes", Poison("test poison"))
}

func newDL(pub DeadLetterPublisher) *deadLetterer {
	return &deadLetterer{topic: "x.dlq", group: "g", pub: pub, now: time.Now}
}

func TestDeadLetterRecordKeepsOriginalAndAddsHeaders(t *testing.T) {
	src := &kgo.Record{
		Topic: "x", Partition: 3, Offset: 42, Key: []byte("k\x00"), Value: []byte("\xff\xfe raw"),
		Headers: []kgo.RecordHeader{{Key: "traceparent", Value: []byte("00-abc")}, {Key: "dup", Value: []byte("1")}, {Key: "dup", Value: []byte("2")}, {Key: "empty"}},
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	got := deadLetterRecord("x.dlq", "g", src, errors.New("boom"), at)
	if got.Topic != "x.dlq" || string(got.Key) != "k\x00" || string(got.Value) != "\xff\xfe raw" {
		t.Errorf("record = %+v", got)
	}
	if !reflect.DeepEqual(got.Headers[:4], src.Headers) {
		t.Errorf("original headers changed: %+v", got.Headers[:4])
	}
	want := map[string]string{
		HeaderSourceTopic: "x", HeaderSourcePart: "3", HeaderSourceOffset: "42", HeaderConsumerGroup: "g",
		HeaderError: "boom", HeaderDeadLetteredAt: "2026-01-02T03:04:05.000000006Z",
	}
	added := map[string]string{}
	for _, h := range got.Headers[4:] {
		added[h.Key] = string(h.Value)
	}
	if !reflect.DeepEqual(added, want) {
		t.Errorf("added headers = %v, want %v", added, want)
	}
	// Mutating the copy must not touch the source.
	got.Value[0] = 0
	if src.Value[0] != 0xff {
		t.Error("dead-letter record shares memory with the source")
	}
}

func TestPoisonSentinels(t *testing.T) {
	mine := Poison("mine")
	wrapped := fmt.Errorf("%w: reason", mine)
	if !errors.Is(wrapped, ErrPoison) || !errors.Is(wrapped, mine) || errors.Is(wrapped, Poison("other")) {
		t.Error("Poison sentinels must satisfy ErrPoison and only themselves")
	}
	if errors.Is(errors.New("db down"), ErrPoison) {
		t.Error("an ordinary error is not poison")
	}
}

func TestProcessDeadLettersPoisonOnlyWhenConfigured(t *testing.T) {
	rec := &kgo.Record{Topic: "x", Value: []byte("v")}
	pub := &fakePublisher{got: make(chan *kgo.Record, 1)}
	if !process(context.Background(), discard(), poisonHandler, rec, newDL(pub)) {
		t.Fatal("poison record was not dead-lettered")
	}
	if pub.calls.Load() != 1 {
		t.Errorf("publishes = %d, want 1", pub.calls.Load())
	}
	// Without a dead-letter publisher the record is retried, not dropped.
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if process(ctx, discard(), poisonHandler, rec, nil) {
		t.Error("poison without a dead-letter topic must keep retrying")
	}
}

// A transient error is never dead-lettered.
func TestProcessRetriesTransientErrors(t *testing.T) {
	pub := &fakePublisher{}
	var n atomic.Int64
	h := func(context.Context, *kgo.Record) error {
		if n.Add(1) < 2 {
			return errors.New("db down")
		}
		return nil
	}
	if !process(context.Background(), discard(), h, &kgo.Record{Topic: "x"}, newDL(pub)) {
		t.Fatal("not processed")
	}
	if pub.calls.Load() != 0 || n.Load() != 2 {
		t.Errorf("publishes = %d (want 0), handler calls = %d (want 2)", pub.calls.Load(), n.Load())
	}
}

// A failing dead-letter publish is retried (the handler is not re-run) and the
// record only counts as handled once the publish is acknowledged.
func TestProcessRetriesFailedDeadLetterPublish(t *testing.T) {
	pub := &fakePublisher{fail: func(n int64) error {
		if n < 3 {
			return errors.New("broker down")
		}
		return nil
	}}
	var handled atomic.Int64
	h := func(ctx context.Context, rec *kgo.Record) error { handled.Add(1); return poisonHandler(ctx, rec) }
	if !process(context.Background(), discard(), h, &kgo.Record{Topic: "x"}, newDL(pub)) {
		t.Fatal("not processed")
	}
	if pub.calls.Load() != 3 || handled.Load() != 1 {
		t.Errorf("publishes = %d (want 3), handler calls = %d (want 1)", pub.calls.Load(), handled.Load())
	}
}

// With a lease already revoked nothing is published; and a publish that keeps
// failing stops, uncommitted, when the lease is revoked.
func TestProcessRevokedLeasePublishesAndCommitsNothing(t *testing.T) {
	pub := &fakePublisher{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if process(ctx, discard(), poisonHandler, &kgo.Record{Topic: "x"}, newDL(pub)) {
		t.Error("process reported success for a revoked lease")
	}
	if pub.calls.Load() != 0 {
		t.Errorf("published %d records for a revoked lease", pub.calls.Load())
	}

	ctx, cancel = context.WithCancel(context.Background())
	failing := &fakePublisher{fail: func(int64) error { cancel(); return errors.New("broker down") }}
	if process(ctx, discard(), poisonHandler, &kgo.Record{Topic: "x"}, newDL(failing)) {
		t.Error("process reported success after revoke during a failing publish")
	}
	if failing.calls.Load() != 1 {
		t.Errorf("publishes after revoke = %d, want exactly the one in flight", failing.calls.Load())
	}
}
