package kafka_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
	"github.com/twmb/franz-go/pkg/kgo"
)

// The lag gauge counts records the group has not committed: the whole backlog
// before the consumer starts, zero once it has caught up, and what arrived
// after it stopped, per partition.
func TestLagMonitorReflectsUnconsumedRecords(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	topic := testsupport.Topic("lag.events")
	group := "lag-" + topic
	group2 := "other-" + topic // never consumes: sees the whole backlog
	ctx := context.Background()
	if err := kafka.EnsureTopic(ctx, brokers, topic, 2); err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	mon, err := kafka.NewLagMonitor(reg, brokers, topic, group, group2)
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Close()
	lag := func(partition string) float64 {
		t.Helper()
		if err := mon.Poll(ctx); err != nil {
			t.Fatal(err)
		}
		return testsupport.MetricValue(t, reg, "kafka_consumer_group_lag", map[string]string{"group": group, "topic": topic, "partition": partition})
	}

	produce(t, brokers, topic, 2, 3)
	if l0, l1 := lag("0"), lag("1"); l0 != 3 || l1 != 3 {
		t.Fatalf("lag before consuming = %v, %v; want 3, 3", l0, l1)
	}

	var handled atomic.Int64
	stop := run(t, brokers, group, topic, func(context.Context, *kgo.Record) error { handled.Add(1); return nil })
	eventually(t, "all records handled and committed", func() bool { return handled.Load() == 6 && lag("0") == 0 && lag("1") == 0 })
	stop()

	// Records arriving while no consumer runs show up as lag on their partition only.
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	for range 4 {
		if err := cl.ProduceSync(ctx, &kgo.Record{Topic: topic, Partition: 1, Value: []byte("x")}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	if l0, l1 := lag("0"), lag("1"); l0 != 0 || l1 != 4 {
		t.Errorf("lag after producing 4 to partition 1 = %v, %v; want 0, 4", l0, l1)
	}
	if got := testsupport.MetricValue(t, reg, "kafka_consumer_group_lag", map[string]string{"group": group2, "partition": "1"}); got != 7 {
		t.Errorf("never-consuming group's lag on partition 1 = %v, want 7", got)
	}
	if got := testsupport.MetricValue(t, reg, "kafka_consumer_group_lag_poll_failures_total", map[string]string{"group": group}); got != 0 {
		t.Errorf("poll failures = %v, want 0", got)
	}
}

// AlsoWatch adds groups on a second topic to the same monitor, reported under
// their own topic label.
func TestLagMonitorWatchesASecondTopic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	first, second := testsupport.Topic("lag.first"), testsupport.Topic("lag.second")
	ctx := context.Background()
	for _, topic := range []string{first, second} {
		if err := kafka.EnsureTopic(ctx, brokers, topic, 1); err != nil {
			t.Fatal(err)
		}
	}
	reg := prometheus.NewRegistry()
	mon, err := kafka.NewLagMonitor(reg, brokers, first, "g1")
	if err != nil {
		t.Fatal(err)
	}
	defer mon.Close()
	mon.AlsoWatch(second, "g2")

	produce(t, brokers, first, 1, 2)
	produce(t, brokers, second, 1, 5)
	if err := mon.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if got := testsupport.MetricValue(t, reg, "kafka_consumer_group_lag", map[string]string{"group": "g1", "topic": first, "partition": "0"}); got != 2 {
		t.Errorf("g1 lag on %s = %v, want 2", first, got)
	}
	if got := testsupport.MetricValue(t, reg, "kafka_consumer_group_lag", map[string]string{"group": "g2", "topic": second, "partition": "0"}); got != 5 {
		t.Errorf("g2 lag on %s = %v, want 5", second, got)
	}
}
