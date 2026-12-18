package kafka

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
)

// TopicPaymentsDLQ is where records from payments.events that can never be
// processed are moved. Every consumer group of payments.events shares it; the
// dlq.consumer-group header says whose handler refused the record.
//
// One topic rather than one per group: a poison record is a property of the
// record, so one place to look, one size metric, one alert and one replay tool
// cover every group, and a new consumer group needs no new topic. The cost is
// that a record every group refuses appears once per group (each group reads
// the same record independently); the replay tool publishes a source record
// once however many groups dead-lettered it.
const TopicPaymentsDLQ = "payments.events.dlq"

// TopicCasesDLQ is the same for cases.events (the triage agent's consumer). It
// follows the payments one in every respect: infinite retention, the dlq.*
// headers, replay by hand with
// cmd/dlq-replay -topic cases.events.dlq -allow-topic cases.events (the replay
// tool refuses any source topic but payments.events unless it is allowed).
const TopicCasesDLQ = "cases.events.dlq"

// Headers the dead-letter path adds. The original record's own headers are kept
// byte for byte, so these all share the "dlq." prefix, which the replay tool
// strips.
const (
	HeaderPrefix         = "dlq."
	HeaderSourceTopic    = "dlq.source-topic"
	HeaderSourcePart     = "dlq.source-partition"
	HeaderSourceOffset   = "dlq.source-offset"
	HeaderConsumerGroup  = "dlq.consumer-group"
	HeaderError          = "dlq.error"
	HeaderDeadLetteredAt = "dlq.timestamp"
	// HeaderTracePrefix prefixes the trace context of the dead-letter publish
	// ("dlq.traceparent"); the record's original traceparent is untouched.
	HeaderTracePrefix = HeaderPrefix

	maxErrorHeader = 1024
)

// ErrPoison marks a handler error that retrying can never fix: the record itself
// is bad. A consumer with a dead-letter topic moves such a record aside and
// commits it; any other error is treated as transient and retried in place.
// Define a package's own sentinel with Poison so errors.Is works for both.
var ErrPoison = errors.New("poison record")

type poisonError struct{ msg string }

func (e *poisonError) Error() string        { return e.msg }
func (e *poisonError) Is(target error) bool { return target == ErrPoison }

// Poison returns a sentinel error that satisfies errors.Is(err, ErrPoison) and
// errors.Is(err, itself). Wrap it (with %w) when returning from a handler.
func Poison(msg string) error { return &poisonError{msg: msg} }

// DeadLetterPublisher publishes one ready-made dead-letter record and returns
// only once it is durably acknowledged.
type DeadLetterPublisher interface {
	Publish(ctx context.Context, rec *kgo.Record) error
}

type producerPublisher struct{ p *Producer }

func (d producerPublisher) Publish(ctx context.Context, rec *kgo.Record) error {
	return d.p.PublishRecord(ctx, rec, HeaderTracePrefix)
}

// ConsumerMetrics are the consumer-side metrics. It is shared by every Consume
// of one process; a nil *ConsumerMetrics records nothing.
//
//	kafka_consumer_dead_lettered_total{group,topic}   records moved to the dead-letter topic
//
// The counter is registered at 0 when Consume starts, so an alert on its
// increase sees the first dead letter.
type ConsumerMetrics struct {
	deadLettered *prometheus.CounterVec
}

// NewConsumerMetrics registers the metrics on reg.
func NewConsumerMetrics(reg prometheus.Registerer) *ConsumerMetrics {
	m := &ConsumerMetrics{deadLettered: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kafka_consumer_dead_lettered_total",
		Help: "Records the consumer group moved to its dead-letter topic because they can never be processed. Topic is the source topic.",
	}, []string{"group", "topic"})}
	reg.MustRegister(m.deadLettered)
	return m
}

func (m *ConsumerMetrics) init(group, topic string) {
	if m != nil {
		m.deadLettered.WithLabelValues(group, topic)
	}
}

func (m *ConsumerMetrics) inc(group, topic string) {
	if m != nil {
		m.deadLettered.WithLabelValues(group, topic).Inc()
	}
}

// deadLetterRecord builds the record published to the dead-letter topic: the
// original key, value and headers byte for byte, then the dlq.* headers.
func deadLetterRecord(dlqTopic, group string, src *kgo.Record, cause error, now time.Time) *kgo.Record {
	headers := make([]kgo.RecordHeader, 0, len(src.Headers)+6)
	for _, h := range src.Headers {
		headers = append(headers, kgo.RecordHeader{Key: h.Key, Value: bytes.Clone(h.Value)})
	}
	add := func(k, v string) { headers = append(headers, kgo.RecordHeader{Key: k, Value: []byte(v)}) }
	add(HeaderSourceTopic, src.Topic)
	add(HeaderSourcePart, strconv.Itoa(int(src.Partition)))
	add(HeaderSourceOffset, strconv.FormatInt(src.Offset, 10))
	add(HeaderConsumerGroup, group)
	add(HeaderError, truncateUTF8(cause.Error(), maxErrorHeader))
	add(HeaderDeadLetteredAt, now.UTC().Format(time.RFC3339Nano))
	return &kgo.Record{
		Topic:   dlqTopic,
		Key:     bytes.Clone(src.Key),
		Value:   bytes.Clone(src.Value),
		Headers: headers,
	}
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
