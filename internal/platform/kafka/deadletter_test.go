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

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// readN reads the first n records of topic, failing if fewer arrive.
func readN(t *testing.T, brokers []string, topic string, n int) []*kgo.Record {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out []*kgo.Record
	for len(out) < n {
		fetches := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("read %d of %d records from %s", len(out), n, topic)
		}
		fetches.EachRecord(func(r *kgo.Record) { out = append(out, r) })
	}
	return out
}

func produceRecords(t *testing.T, brokers []string, recs ...*kgo.Record) {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if err := cl.ProduceSync(context.Background(), recs...).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

func runDLQ(t *testing.T, brokers []string, group, topic string, h kafka.Handler, opts ...kafka.Option) {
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

type fixture struct {
	brokers      []string
	topic, dlq   string
	group        string
	adm          *kafka.Admin
	handledMu    sync.Mutex
	handledOrder []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{brokers: testsupport.Redpanda(t), topic: testsupport.Topic("dlq.src"), dlq: testsupport.Topic("dlq.dead"), group: testsupport.Group("dlq-group")}
	ctx := context.Background()
	for _, tp := range []string{f.topic, f.dlq} {
		if err := kafka.EnsureTopic(ctx, f.brokers, tp, 1); err != nil {
			t.Fatal(err)
		}
	}
	adm, err := kafka.NewAdmin(f.brokers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adm.Close)
	f.adm = adm
	return f
}

func (f *fixture) handler(h func(*kgo.Record) error) kafka.Handler {
	return func(_ context.Context, rec *kgo.Record) error {
		if err := h(rec); err != nil {
			return err
		}
		f.handledMu.Lock()
		f.handledOrder = append(f.handledOrder, string(rec.Value))
		f.handledMu.Unlock()
		return nil
	}
}

func (f *fixture) handled() []string {
	f.handledMu.Lock()
	defer f.handledMu.Unlock()
	return append([]string(nil), f.handledOrder...)
}

func (f *fixture) committed(t *testing.T) int64 {
	t.Helper()
	n, err := f.adm.Committed(context.Background(), f.group, f.topic)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

var errBadRecord = kafka.Poison("bad record")

// A poison record is published to the dead-letter topic with its exact key,
// value and headers plus the dlq.* headers, then committed, and the records
// behind it are still processed.
func TestPoisonRecordIsDeadLetteredAndConsumptionContinues(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	f := newFixture(t)
	poisonValue := []byte("\xff\xff not protobuf \x00")
	produceRecords(t, f.brokers,
		&kgo.Record{Topic: f.topic, Value: []byte("ok-0")},
		&kgo.Record{Topic: f.topic, Key: []byte("acc-poison"), Value: poisonValue, Headers: []kgo.RecordHeader{
			{Key: "traceparent", Value: []byte("00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")},
			{Key: "dup", Value: []byte("1")}, {Key: "dup", Value: []byte("2")},
		}},
		&kgo.Record{Topic: f.topic, Value: []byte("ok-2")},
	)
	reg := prometheus.NewRegistry()
	m := kafka.NewConsumerMetrics(reg)
	runDLQ(t, f.brokers, f.group, f.topic, f.handler(func(rec *kgo.Record) error {
		if rec.Offset == 1 {
			return fmt.Errorf("%w: unparseable", errBadRecord)
		}
		return nil
	}), kafka.WithDeadLetterTopic(f.dlq), kafka.WithMetrics(m))

	eventually(t, "all three records committed", func() bool { return f.committed(t) == 3 })
	if got, want := f.handled(), []string{"ok-0", "ok-2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("handled %v, want %v (the record behind the poison one must be processed)", got, want)
	}
	dl := readN(t, f.brokers, f.dlq, 1)[0]
	if string(dl.Key) != "acc-poison" || string(dl.Value) != string(poisonValue) {
		t.Errorf("dead letter key/value = %q / %q", dl.Key, dl.Value)
	}
	hdr := map[string]string{}
	for _, h := range dl.Headers {
		hdr[h.Key] += string(h.Value) + "|"
	}
	for k, want := range map[string]string{
		"traceparent": "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01|", "dup": "1|2|",
		kafka.HeaderSourceTopic: f.topic + "|", kafka.HeaderSourcePart: "0|", kafka.HeaderSourceOffset: "1|",
		kafka.HeaderConsumerGroup: f.group + "|", kafka.HeaderError: "bad record: unparseable|",
	} {
		if hdr[k] != want {
			t.Errorf("header %s = %q, want %q", k, hdr[k], want)
		}
	}
	if ts, err := time.Parse(time.RFC3339Nano, hdr[kafka.HeaderDeadLetteredAt][:len(hdr[kafka.HeaderDeadLetteredAt])-1]); err != nil || time.Since(ts) > time.Minute {
		t.Errorf("timestamp header = %q (%v)", hdr[kafka.HeaderDeadLetteredAt], err)
	}
	if n := testutil.ToFloat64(counter(t, reg, f.group, f.topic)); n != 1 {
		t.Errorf("dead_lettered_total = %v, want 1", n)
	}
}

func counter(t *testing.T, reg *prometheus.Registry, group, topic string) prometheus.Collector {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "kafka_consumer_dead_lettered_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			l := map[string]string{}
			for _, p := range m.GetLabel() {
				l[p.GetName()] = p.GetValue()
			}
			if l["group"] == group && l["topic"] == topic {
				c := prometheus.NewCounter(prometheus.CounterOpts{Name: "snapshot"})
				c.Add(m.GetCounter().GetValue())
				return c
			}
		}
	}
	t.Fatalf("no dead_lettered_total series for %s %s", group, topic)
	return nil
}

// A transient error is retried in place and never dead-lettered.
func TestTransientErrorIsRetriedNotDeadLettered(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	f := newFixture(t)
	produceRecords(t, f.brokers, &kgo.Record{Topic: f.topic, Value: []byte("ok-0")}, &kgo.Record{Topic: f.topic, Value: []byte("ok-1")})
	var failures atomic.Int64
	runDLQ(t, f.brokers, f.group, f.topic, f.handler(func(rec *kgo.Record) error {
		if rec.Offset == 0 && failures.Add(1) <= 2 {
			return errors.New("database unavailable")
		}
		return nil
	}), kafka.WithDeadLetterTopic(f.dlq))
	eventually(t, "both records committed", func() bool { return f.committed(t) == 2 })
	if failures.Load() != 3 {
		t.Errorf("handler calls for the failing record = %d, want 3 (2 failures and a success)", failures.Load())
	}
	if n, err := kafka.EndOffsets(context.Background(), f.brokers, f.dlq); err != nil || n != 0 {
		t.Errorf("dead-letter topic holds %d records (%v), want 0", n, err)
	}
}

// brokenThenReal fails the first n dead-letter publishes, then publishes for real.
type brokenThenReal struct {
	fail  int64
	calls atomic.Int64
	inner *kafka.Producer
}

func (b *brokenThenReal) Publish(ctx context.Context, rec *kgo.Record) error {
	if b.calls.Add(1) <= b.fail {
		return errors.New("simulated dead-letter publish failure")
	}
	return b.inner.PublishRecord(ctx, rec, kafka.HeaderTracePrefix)
}

// If the dead-letter publish fails the record is not committed, nothing behind
// it is processed, and the publish is retried until it lands.
func TestFailedDeadLetterPublishDoesNotCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	f := newFixture(t)
	produceRecords(t, f.brokers,
		&kgo.Record{Topic: f.topic, Key: []byte("k"), Value: []byte("poison")},
		&kgo.Record{Topic: f.topic, Value: []byte("ok-1")},
	)
	prod, err := kafka.NewProducer(f.brokers, f.dlq, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(prod.Close)
	pub := &brokenThenReal{fail: 2, inner: prod}
	runDLQ(t, f.brokers, f.group, f.topic, f.handler(func(rec *kgo.Record) error {
		if string(rec.Value) == "poison" {
			return errBadRecord
		}
		return nil
	}), kafka.WithDeadLetterTopic(f.dlq), kafka.WithDeadLetterPublisher(pub))

	eventually(t, "the publish was attempted twice and failed", func() bool { return pub.calls.Load() >= 2 })
	if c := f.committed(t); c != 0 {
		t.Errorf("committed %d while the dead-letter publish was failing, want 0", c)
	}
	if h := f.handled(); len(h) != 0 {
		t.Errorf("handled %v behind an undelivered dead letter", h)
	}
	eventually(t, "both records committed once the publish worked", func() bool { return f.committed(t) == 2 })
	if got := readN(t, f.brokers, f.dlq, 1)[0]; string(got.Value) != "poison" {
		t.Errorf("dead letter value = %q", got.Value)
	}
	if n, _ := kafka.EndOffsets(context.Background(), f.brokers, f.dlq); n != 1 {
		t.Errorf("dead-letter topic holds %d records, want 1", n)
	}
}

// The dead-letter topic is created with no time or size limit, so records no one
// replays are never deleted silently. An ordinary topic keeps the broker default.
func TestEnsureDeadLetterTopicKeepsRecordsForever(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	dead, plain := testsupport.Topic("retention.dlq"), testsupport.Topic("retention.plain")
	if err := kafka.EnsureDeadLetterTopic(ctx, logging.New(io.Discard, "test"), brokers, dead); err != nil {
		t.Fatal(err)
	}
	if err := kafka.EnsureTopic(ctx, brokers, plain, 1); err != nil {
		t.Fatal(err)
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	adm := kadm.NewClient(cl)
	get := func(topic, key string) string {
		t.Helper()
		rcs, err := adm.DescribeTopicConfigs(ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := rcs.On(topic, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cfg.Configs {
			if c.Key == key {
				return c.MaybeValue()
			}
		}
		t.Fatalf("no config %s on %s", key, topic)
		return ""
	}
	if got := get(dead, "retention.ms"); got != "-1" {
		t.Errorf("dead-letter retention.ms = %q, want -1", got)
	}
	if got := get(plain, "retention.ms"); got == "-1" {
		t.Errorf("an ordinary topic has infinite retention (%q); only the DLQ should", got)
	}
}

// A watched topic's size is reported, and a failed size poll has its own
// counter, not a lag-poll label.
func TestWatchSizeReportsRecordsAndOwnFailureCounter(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	topic, missing := testsupport.Topic("size.dlq"), testsupport.Topic("size.missing")
	if err := kafka.EnsureTopic(ctx, brokers, topic, 1); err != nil {
		t.Fatal(err)
	}
	produceRecords(t, brokers, &kgo.Record{Topic: topic, Value: []byte("a")}, &kgo.Record{Topic: topic, Value: []byte("b")})
	reg := prometheus.NewRegistry()
	mon, err := kafka.NewLagMonitor(reg, brokers, topic, "g")
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Close()
	mon.WatchSize(reg, topic, missing)
	if err := mon.Poll(ctx); err == nil {
		t.Fatal("poll of a missing watched topic succeeded")
	}
	if got := testsupport.MetricValue(t, reg, "kafka_topic_records", map[string]string{"topic": topic}); got != 2 {
		t.Errorf("kafka_topic_records = %v, want 2", got)
	}
	if got := testsupport.MetricValue(t, reg, "kafka_topic_size_poll_failures_total", map[string]string{"topic": missing}); got != 1 {
		t.Errorf("size poll failures for the missing topic = %v, want 1", got)
	}
	if got := testsupport.MetricValue(t, reg, "kafka_consumer_group_lag_poll_failures_total", map[string]string{"group": "g", "topic": topic}); got != 0 {
		t.Errorf("a size failure leaked into the lag poll failure counter: %v", got)
	}
}
