package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// LagMonitor exports how far consumer groups are behind a topic, per partition:
// the partition's high watermark minus the group's committed offset. A
// partition a group has never committed on counts from the log start, so a
// group that has not started yet shows the whole backlog. It measures what the
// broker knows, so it should run in a process other than the consumers: then a
// crashed or stopped consumer still shows its lag growing, and a consumer
// stalled on a poison record shows it too. (If the monitor's own process dies,
// its series go stale: alert on up for that job.)
//
// One monitor watches several groups on one topic and owns the metrics (labels
// group, topic, partition; bounded by the groups and the topic's partitions):
//
//	kafka_consumer_group_lag                                  records behind
//	kafka_consumer_group_lag_last_success_timestamp_seconds   last successful poll of that group
//	kafka_consumer_group_lag_poll_failures_total              failed polls
type LagMonitor struct {
	adm         *kadm.Client
	client      *kgo.Client
	watches     []watch
	topic       string
	lag         *prometheus.GaugeVec
	lastSuccess *prometheus.GaugeVec
	pollsFailed *prometheus.CounterVec
	sizeTopics  []string
	size        *prometheus.GaugeVec
	sizeFailed  *prometheus.CounterVec
}

// watch is one consumer group on one topic.
type watch struct{ topic, group string }

// NewLagMonitor registers the lag metrics on reg and connects (lazily) to brokers.
// Close it when done.
func NewLagMonitor(reg prometheus.Registerer, brokers []string, topic string, groups ...string) (*LagMonitor, error) {
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}
	m := &LagMonitor{
		adm: kadm.NewClient(c), client: c, topic: topic,
		lag: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kafka_consumer_group_lag",
			Help: "Records between the partition's high watermark and the consumer group's committed offset.",
		}, []string{"group", "topic", "partition"}),
		lastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kafka_consumer_group_lag_last_success_timestamp_seconds",
			Help: "Unix time of the last successful lag poll of the group; if it stops advancing the lag series are stale.",
		}, []string{"group", "topic"}),
		pollsFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kafka_consumer_group_lag_poll_failures_total",
			Help: "Lag polls that failed (broker unreachable, topic missing).",
		}, []string{"group", "topic"}),
	}
	reg.MustRegister(m.lag, m.lastSuccess, m.pollsFailed)
	m.AlsoWatch(topic, groups...)
	return m, nil
}

// AlsoWatch adds groups consuming another topic (the metrics' topic label tells
// them apart). Call it before Run.
func (m *LagMonitor) AlsoWatch(topic string, groups ...string) {
	for _, g := range groups {
		m.watches = append(m.watches, watch{topic, g})
		m.pollsFailed.WithLabelValues(g, topic)
	}
}

// WatchSize also exports how many records each of topics holds (end minus start
// offset, summed over partitions) as kafka_topic_records{topic}. It is meant for
// dead-letter topics: a non-zero value is the number of records waiting for a
// person (it falls only when retention trims the topic). A topic that does not
// exist makes Poll fail, so create it first. Call it before Run.
func (m *LagMonitor) WatchSize(reg prometheus.Registerer, topics ...string) {
	m.size = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kafka_topic_records",
		Help: "Records currently held by a watched topic (for the dead-letter topic: records awaiting inspection or replay).",
	}, []string{"topic"})
	m.sizeFailed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kafka_topic_size_poll_failures_total",
		Help: "Polls of a watched topic's size that failed (broker unreachable, topic missing).",
	}, []string{"topic"})
	reg.MustRegister(m.size, m.sizeFailed)
	for _, t := range topics {
		m.sizeFailed.WithLabelValues(t)
	}
	m.sizeTopics = topics
}

// Close releases the Kafka connection.
func (m *LagMonitor) Close() { m.client.Close() }

// Poll reads the offsets once for every group and updates the gauges. On a
// group's error its gauges keep their last values and its failure counter
// rises; the first error is returned after all groups have been tried.
func (m *LagMonitor) Poll(ctx context.Context) error {
	var first error
	for _, w := range m.watches {
		if err := m.poll(ctx, w); err != nil {
			m.pollsFailed.WithLabelValues(w.group, w.topic).Inc()
			if first == nil {
				first = fmt.Errorf("group %s on %s: %w", w.group, w.topic, err)
			}
		}
	}
	for _, t := range m.sizeTopics {
		if err := m.pollSize(ctx, t); err != nil {
			m.sizeFailed.WithLabelValues(t).Inc()
			if first == nil {
				first = fmt.Errorf("topic %s size: %w", t, err)
			}
		}
	}
	return first
}

func (m *LagMonitor) pollSize(ctx context.Context, topic string) error {
	ends, err := m.adm.ListEndOffsets(ctx, topic)
	if err != nil {
		return fmt.Errorf("list end offsets: %w", err)
	}
	starts, err := m.adm.ListStartOffsets(ctx, topic)
	if err != nil {
		return fmt.Errorf("list start offsets: %w", err)
	}
	if err := errors.Join(ends.Error(), starts.Error()); err != nil {
		return err
	}
	var n int64
	ends.Each(func(end kadm.ListedOffset) {
		from := int64(0)
		if s, ok := starts.Lookup(topic, end.Partition); ok {
			from = s.Offset
		}
		n += max(end.Offset-from, 0)
	})
	m.size.WithLabelValues(topic).Set(float64(n))
	return nil
}

func (m *LagMonitor) poll(ctx context.Context, w watch) error {
	group, topic := w.group, w.topic
	ends, err := m.adm.ListEndOffsets(ctx, topic)
	if err != nil {
		return fmt.Errorf("list end offsets: %w", err)
	}
	if err := ends.Error(); err != nil {
		return fmt.Errorf("list end offsets: %w", err)
	}
	starts, err := m.adm.ListStartOffsets(ctx, topic)
	if err != nil {
		return fmt.Errorf("list start offsets: %w", err)
	}
	if err := starts.Error(); err != nil {
		return fmt.Errorf("list start offsets: %w", err)
	}
	committed, err := m.adm.FetchOffsetsForTopics(ctx, group, topic)
	if err != nil {
		return fmt.Errorf("fetch committed offsets: %w", err)
	}
	ends.Each(func(end kadm.ListedOffset) {
		from := int64(0)
		if s, ok := starts.Lookup(topic, end.Partition); ok {
			from = s.Offset
		}
		if c, ok := committed.Lookup(topic, end.Partition); ok && c.Err == nil && c.At >= 0 {
			from = c.At
		}
		lag := max(end.Offset-from, 0)
		m.lag.WithLabelValues(group, topic, strconv.Itoa(int(end.Partition))).Set(float64(lag))
	})
	m.lastSuccess.WithLabelValues(group, topic).SetToCurrentTime()
	return nil
}

// Run polls every interval until ctx is cancelled, logging failures at most
// once per failing stretch.
func (m *LagMonitor) Run(ctx context.Context, log *slog.Logger, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	failing := false
	for {
		pctx, cancel := context.WithTimeout(ctx, interval)
		err := m.Poll(pctx)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil && !failing:
			log.Warn("consumer lag poll failed", "topic", m.topic, "error", err)
			failing = true
		case err == nil:
			failing = false
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
