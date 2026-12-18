// Package kafka holds shared Kafka plumbing. It uses only the Kafka API, so it
// works against Redpanda and Apache Kafka alike.
package kafka

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const tracerName = "github.com/TheJacobRoberts/casefile/internal/platform/kafka"

// Producer publishes records synchronously: Publish returns only once the
// broker has acknowledged the record from all in-sync replicas, or fails
// within the publish timeout. A failed or timed-out publish has an unknown
// outcome: the record may still be delivered later, so callers must treat a
// failure as "retry; may duplicate".
type Producer struct {
	client  *kgo.Client
	topic   string
	timeout time.Duration
}

// NewProducer connects a producer with a default topic (which PublishTo can override). publishTimeout bounds
// every Publish call, including while the broker is unreachable.
func NewProducer(brokers []string, topic string, publishTimeout time.Duration) (*Producer, error) {
	c, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.DefaultProduceTopic(topic),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		// Gives up on (and drops) a buffered record instead of retrying forever.
		kgo.RecordDeliveryTimeout(publishTimeout),
		kgo.ProduceRequestTimeout(publishTimeout),
		kgo.RequestTimeoutOverhead(publishTimeout),
		kgo.RecordRetries(3),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}
	return &Producer{client: c, topic: topic, timeout: publishTimeout}, nil
}

// Publish sends one record to the producer's topic and waits for the
// acknowledgement.
func (p *Producer) Publish(ctx context.Context, key, value []byte) error {
	return p.PublishTo(ctx, "", key, value, nil)
}

// PublishTo sends one record to topic (the producer's own topic when empty) with
// optional headers and waits for the acknowledgement. The outbox relay uses it,
// since each row names its own topic.
func (p *Producer) PublishTo(ctx context.Context, topic string, key, value []byte, headers map[string]string) error {
	if topic == "" {
		topic = p.topic
	}
	rec := &kgo.Record{Topic: topic, Key: key, Value: value}
	// Sorted, so the same row always produces the same record.
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: name, Value: []byte(headers[name])})
	}
	return p.publish(ctx, rec, true, "")
}

// PublishRecord sends rec (whose Topic must be set) exactly as given, headers
// included, and waits for the acknowledgement. Unlike PublishTo it keeps an
// existing trace context header: the publish span's context is added under
// traceHeaderPrefix+name (for example "dlq.traceparent") so the original
// record's headers stay byte for byte as they were. With an empty prefix no
// trace context is added at all.
func (p *Producer) PublishRecord(ctx context.Context, rec *kgo.Record, traceHeaderPrefix string) error {
	if rec.Topic == "" {
		return errors.New("publish record: no topic")
	}
	return p.publish(ctx, rec, false, traceHeaderPrefix)
}

// publish sends rec. With replace the trace context replaces the record's own
// trace headers; otherwise it is added with the prefix (none when empty).
func (p *Producer) publish(ctx context.Context, rec *kgo.Record, replace bool, tracePrefix string) error {
	topic := rec.Topic
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	// The publish span is a child of the caller's span, and its context travels
	// in the record's headers, so the consumer's span becomes its child.
	ctx, span := otel.Tracer(tracerName).Start(ctx, topic+" publish", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("messaging.system", "kafka"), attribute.String("messaging.destination.name", topic),
			attribute.String("messaging.operation.type", "send")))
	defer span.End()
	if replace {
		otel.GetTextMapPropagator().Inject(ctx, headerCarrier{rec})
	} else if tracePrefix != "" {
		scratch := &kgo.Record{}
		otel.GetTextMapPropagator().Inject(ctx, headerCarrier{scratch})
		for _, h := range scratch.Headers {
			rec.Headers = append(rec.Headers, kgo.RecordHeader{Key: tracePrefix + h.Key, Value: h.Value})
		}
	}
	// Wait on ctx ourselves: ProduceSync can block past the context when a
	// request is in flight on a connection to a dead broker.
	done := make(chan error, 1)
	p.client.Produce(ctx, rec, func(_ *kgo.Record, err error) {
		done <- err
	})
	select {
	case err := <-done:
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return fmt.Errorf("publish to %s: %w", topic, err)
		}
		span.SetAttributes(attribute.Int64("messaging.kafka.offset", rec.Offset), attribute.Int64("messaging.destination.partition.id", int64(rec.Partition)))
		return nil
	case <-ctx.Done():
		span.RecordError(ctx.Err())
		span.SetStatus(codes.Error, ctx.Err().Error())
		return fmt.Errorf("publish to %s: %w", topic, ctx.Err())
	}
}

// Ping checks that a broker is reachable.
func (p *Producer) Ping(ctx context.Context) error {
	return p.client.Ping(ctx)
}

// Close releases the client.
func (p *Producer) Close() { p.client.Close() }
