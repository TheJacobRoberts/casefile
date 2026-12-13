// Package kafka holds shared Kafka plumbing. It uses only the Kafka API, so it
// works against Redpanda and Apache Kafka alike.
package kafka

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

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

// NewProducer connects a producer for a single topic. publishTimeout bounds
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

// Publish sends one record and waits for the acknowledgement.
func (p *Producer) Publish(ctx context.Context, key, value []byte) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	// Wait on ctx ourselves: ProduceSync can block past the context when a
	// request is in flight on a connection to a dead broker.
	done := make(chan error, 1)
	p.client.Produce(ctx, &kgo.Record{Key: key, Value: value}, func(_ *kgo.Record, err error) {
		done <- err
	})
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("publish to %s: %w", p.topic, err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("publish to %s: %w", p.topic, ctx.Err())
	}
}

// Ping checks that a broker is reachable.
func (p *Producer) Ping(ctx context.Context) error {
	return p.client.Ping(ctx)
}

// Close releases the client.
func (p *Producer) Close() { p.client.Close() }
