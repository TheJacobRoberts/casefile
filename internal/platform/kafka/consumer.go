package kafka

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// Handler processes one record. A non-nil error means the record was not
// processed and must be retried; the offset is not committed.
type Handler func(ctx context.Context, rec *kgo.Record) error

// retryDelay is the pause before a failed record is retried.
const retryDelay = time.Second

// Consume reads topic as part of consumer group group and calls h for each
// record, in partition order. Offsets are committed only after h returns nil, so
// a crash or a handler error leads to redelivery, never to a skipped record.
// A failing record is retried until it succeeds or ctx is cancelled. Consume
// returns nil when ctx is cancelled.
func Consume(ctx context.Context, log *slog.Logger, brokers []string, group, topic string, h Handler) error {
	c, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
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
			log.Warn("kafka fetch error", "topic", ferr.Topic, "partition", ferr.Partition, "error", ferr.Err)
		}
		var commitErr error
		fetches.EachRecord(func(rec *kgo.Record) {
			if commitErr != nil {
				return
			}
			for {
				err := h(ctx, rec)
				if err == nil {
					break
				}
				if ctx.Err() != nil {
					commitErr = ctx.Err()
					return
				}
				log.Error("processing failed, retrying", "topic", rec.Topic, "partition", rec.Partition, "offset", rec.Offset, "error", err)
				select {
				case <-ctx.Done():
					commitErr = ctx.Err()
					return
				case <-time.After(retryDelay):
				}
			}
			if err := c.CommitRecords(ctx, rec); err != nil {
				log.Warn("offset commit failed; the record may be redelivered", "offset", rec.Offset, "error", err)
			}
		})
		if commitErr != nil {
			return nil
		}
	}
}
