package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Handler processes one record. A non-nil error means the record was not
// processed and must be retried; the offset is not committed.
type Handler func(ctx context.Context, rec *kgo.Record) error

// retryDelay is the pause before a failed record is retried.
const retryDelay = time.Second

// partition identifies one topic partition.
type partition struct {
	topic string
	id    int32
}

// lease is this consumer's claim on one assigned partition. Its context is
// cancelled when the partition is revoked or lost, or the consumer stops.
type lease struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// ownership tracks which partitions this consumer currently owns. A rebalance
// can take a partition away while a record from it is still being retried; the
// new owner then restarts from the committed offset, so a late commit from the
// old owner would rewind it. Leases let the retry loop notice the revoke, and
// commitIfOwned makes "still owned" and "commit" atomic with respect to the
// revoke callback.
type ownership struct {
	mu     sync.Mutex
	leases map[partition]*lease
}

func newOwnership() *ownership { return &ownership{leases: map[partition]*lease{}} }

func (o *ownership) assign(parent context.Context, parts map[string][]int32) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for topic, ids := range parts {
		for _, id := range ids {
			k := partition{topic, id}
			if old := o.leases[k]; old != nil {
				old.cancel()
			}
			ctx, cancel := context.WithCancel(parent)
			o.leases[k] = &lease{ctx: ctx, cancel: cancel}
		}
	}
}

// revoke cancels the leases. It waits for an in-flight commit to finish, and
// once it returns no further commit for these partitions can happen.
func (o *ownership) revoke(parts map[string][]int32) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for topic, ids := range parts {
		for _, id := range ids {
			k := partition{topic, id}
			if l := o.leases[k]; l != nil {
				l.cancel()
				delete(o.leases, k)
			}
		}
	}
}

func (o *ownership) lease(topic string, id int32) *lease {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.leases[partition{topic, id}]
}

// commitIfOwned calls commit unless the lease has been revoked. It reports
// whether commit was called.
func (o *ownership) commitIfOwned(l *lease, commit func() error) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if l.ctx.Err() != nil {
		return false, nil
	}
	return true, commit()
}

// Option configures Consume.
type Option func(*consumeConfig)

type consumeConfig struct {
	dlqTopic string
	dlq      DeadLetterPublisher
	metrics  *ConsumerMetrics
}

// WithDeadLetterTopic turns on dead-lettering: when the handler returns an error
// satisfying errors.Is(err, ErrPoison), Consume publishes the record to topic
// and only then commits its offset. Without this option a poison record is
// retried like any other error.
func WithDeadLetterTopic(topic string) Option { return func(c *consumeConfig) { c.dlqTopic = topic } }

// WithDeadLetterPublisher replaces the publisher used for the dead-letter topic
// (set with WithDeadLetterTopic); tests use it to make the publish fail.
func WithDeadLetterPublisher(p DeadLetterPublisher) Option {
	return func(c *consumeConfig) { c.dlq = p }
}

// WithMetrics records the consumer's metrics.
func WithMetrics(m *ConsumerMetrics) Option { return func(c *consumeConfig) { c.metrics = m } }

// dlqPublishTimeout bounds each attempt to publish a dead letter.
const dlqPublishTimeout = 5 * time.Second

// deadLetterer moves one poison record to the dead-letter topic.
type deadLetterer struct {
	topic   string
	group   string
	pub     DeadLetterPublisher
	metrics *ConsumerMetrics
	now     func() time.Time
}

// send makes one attempt to publish rec and reports whether it was acknowledged.
func (d *deadLetterer) send(ctx context.Context, log *slog.Logger, rec *kgo.Record, cause error) bool {
	dl := deadLetterRecord(d.topic, d.group, rec, cause, d.now())
	if err := d.pub.Publish(ctx, dl); err != nil {
		log.ErrorContext(ctx, "dead-letter publish failed, retrying", "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "dlq", d.topic, "error", err)
		return false
	}
	d.metrics.inc(d.group, rec.Topic)
	log.WarnContext(ctx, "poison record moved to the dead-letter topic", "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "group", d.group, "dlq", d.topic, "error", cause)
	return true
}

// Consume reads topic as part of consumer group group and calls h for each
// record, in partition order. Offsets are committed only after h returns nil, so
// a crash or a handler error leads to redelivery, never to a skipped record.
// A failing record is retried until it succeeds, its partition is revoked, or
// ctx is cancelled. The context passed to h is cancelled when the record's
// partition is revoked. After a revoke the record is abandoned without a commit
// (the new owner redelivers it), so a stale consumer never rewinds the new
// owner's offset. Consume returns nil when ctx is cancelled.
//
// With WithDeadLetterTopic, an error satisfying errors.Is(err, ErrPoison) is not
// retried: the record is published to the dead-letter topic (original key, value
// and headers, plus dlq.* headers) and, once that is acknowledged, committed. A
// failing dead-letter publish is retried without committing, so the record is
// never lost; every other error stays a retry in place. The publish uses the
// partition's lease context, so a revoke abandons it, and the commit is the same
// lease-checked commit as for any record. A publish already in flight when the
// partition is revoked may still land, and the new owner then dead-letters the
// record again: delivery to the dead-letter topic is at least once.
func Consume(ctx context.Context, log *slog.Logger, brokers []string, group, topic string, h Handler, opts ...Option) error {
	var cfg consumeConfig
	for _, o := range opts {
		o(&cfg)
	}
	var dl *deadLetterer
	if cfg.dlqTopic != "" {
		pub := cfg.dlq
		if pub == nil {
			p, err := NewProducer(brokers, cfg.dlqTopic, dlqPublishTimeout)
			if err != nil {
				return fmt.Errorf("create dead-letter producer: %w", err)
			}
			defer p.Close()
			pub = producerPublisher{p}
		}
		dl = &deadLetterer{topic: cfg.dlqTopic, group: group, pub: pub, metrics: cfg.metrics, now: time.Now}
		cfg.metrics.init(group, topic)
	}
	owned := newOwnership()
	c, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.OnPartitionsAssigned(func(_ context.Context, _ *kgo.Client, parts map[string][]int32) {
			owned.assign(ctx, parts)
		}),
		kgo.OnPartitionsRevoked(func(_ context.Context, _ *kgo.Client, parts map[string][]int32) {
			owned.revoke(parts)
		}),
		kgo.OnPartitionsLost(func(_ context.Context, _ *kgo.Client, parts map[string][]int32) {
			owned.revoke(parts)
		}),
	)
	if err != nil {
		return fmt.Errorf("create kafka client: %w", err)
	}
	defer c.Close()

	for {
		fetches := c.PollFetches(ctx)
		if ctx.Err() != nil {
			return nil
		}
		for _, ferr := range fetches.Errors() {
			log.WarnContext(ctx, "kafka fetch error", "topic", ferr.Topic, "partition", ferr.Partition, "error", ferr.Err)
		}
		// Take the leases now: a record whose partition is revoked after this
		// point is abandoned, and one revoked before it has no lease.
		leases := map[partition]*lease{}
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			leases[partition{p.Topic, p.Partition}] = owned.lease(p.Topic, p.Partition)
		})
		fetches.EachRecord(func(rec *kgo.Record) {
			l := leases[partition{rec.Topic, rec.Partition}]
			if l == nil || l.ctx.Err() != nil {
				return // not ours any more; the new owner redelivers it
			}
			if !process(l.ctx, log, h, rec, dl) {
				return
			}
			committed, err := owned.commitIfOwned(l, func() error { return c.CommitRecords(ctx, rec) })
			if err != nil {
				log.WarnContext(l.ctx, "offset commit failed; the record may be redelivered", "offset", rec.Offset, "error", err)
			}
			if !committed {
				log.InfoContext(l.ctx, "partition revoked before commit; record left for the new owner", "partition", rec.Partition, "offset", rec.Offset)
			}
		})
	}
}

// process calls h until it succeeds, or, with a dead-letter publisher, until the
// record has been dead-lettered. It returns false if the lease context ends first
// (revoked or shutting down), in which case nothing may be committed.
//
// Each attempt runs in its own consumer span, a child of the span that published
// the record (taken from the record's headers), and h receives that span's
// context. The dead-letter publish runs inside the span of the attempt that
// failed, so the dead letter is linked to the trace of the record.
func process(ctx context.Context, log *slog.Logger, h Handler, rec *kgo.Record, dl *deadLetterer) bool {
	parent := otel.GetTextMapPropagator().Extract(ctx, headerCarrier{rec})
	for {
		sctx, span := otel.Tracer(tracerName).Start(parent, rec.Topic+" process", trace.WithSpanKind(trace.SpanKindConsumer),
			trace.WithAttributes(attribute.String("messaging.system", "kafka"), attribute.String("messaging.destination.name", rec.Topic),
				attribute.String("messaging.operation.type", "process"), attribute.Int64("messaging.destination.partition.id", int64(rec.Partition)),
				attribute.Int64("messaging.kafka.offset", rec.Offset)))
		err := h(sctx, rec)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		if err != nil && dl != nil && errors.Is(err, ErrPoison) {
			// Retrying cannot help. Publish the dead letter, retrying only the
			// publish; never skip the record unless it is acknowledged.
			for ctx.Err() == nil {
				if dl.send(sctx, log, rec, err) {
					span.End()
					return true
				}
				select {
				case <-ctx.Done():
				case <-time.After(retryDelay):
				}
			}
			span.End()
			return false
		}
		span.End()
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			return true
		}
		log.ErrorContext(sctx, "processing failed, retrying", "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "error", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(retryDelay):
		}
	}
}
