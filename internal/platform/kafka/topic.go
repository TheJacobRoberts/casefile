package kafka

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Topic names shared between contexts. Payment and action events are keyed by account
// ID and case events by case ID.
const (
	TopicPaymentsEvents = "payments.events"
	TopicCasesEvents    = "cases.events"
	TopicActionsEvents  = "actions.events"
)

// EnsureTopic creates the topic if it does not exist. It is safe to call from
// every service at startup.
func EnsureTopic(ctx context.Context, brokers []string, topic string, partitions int32) error {
	return EnsureTopicWithConfig(ctx, brokers, topic, partitions, nil)
}

// EnsureTopicWithConfig is EnsureTopic with topic configs applied when it
// creates the topic. An existing topic is left as it is, configs included.
func EnsureTopicWithConfig(ctx context.Context, brokers []string, topic string, partitions int32, configs map[string]*string) error {
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return fmt.Errorf("create kafka client: %w", err)
	}
	defer c.Close()

	// replication factor -1 uses the broker default.
	res, err := kadm.NewClient(c).CreateTopic(ctx, partitions, -1, configs, topic)
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create topic %s: %w", topic, err)
	}
	if res.Err != nil && !errors.Is(res.Err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create topic %s: %w", topic, res.Err)
	}
	return nil
}

// Startup retry policy of EnsureTopics.
const (
	ensureAttempts = 30
	ensureTimeout  = 5 * time.Second
	ensureDelay    = 2 * time.Second
)

// EnsureTopics waits for the broker to come up, then creates each topic that does
// not exist, retrying for about a minute (a service usually starts alongside
// its broker). It returns the last error once the attempts are used up, or
// ctx's error if ctx ends first.
func EnsureTopics(ctx context.Context, log *slog.Logger, brokers []string, partitions int32, topics ...string) error {
	return retryEnsure(ctx, log, func(tctx context.Context) error {
		for _, topic := range topics {
			if err := EnsureTopic(tctx, brokers, topic, partitions); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeadLetterTopicConfig keeps dead letters until a person deals with them: no
// time or size limit. Records nobody replays must not be deleted silently by
// the broker's default retention. The cost is that the topic only grows;
// trimming it is a deliberate, manual act (see docs/runbooks/dead-letter-queue.md).
func DeadLetterTopicConfig() map[string]*string {
	minusOne := "-1"
	return map[string]*string{"retention.ms": &minusOne, "retention.bytes": &minusOne}
}

// EnsureDeadLetterTopic is EnsureTopics for one single-partition dead-letter
// topic created with infinite retention. A topic that already exists keeps its
// settings: change those by hand (the runbook has the command).
func EnsureDeadLetterTopic(ctx context.Context, log *slog.Logger, brokers []string, topic string) error {
	return retryEnsure(ctx, log, func(tctx context.Context) error {
		return EnsureTopicWithConfig(tctx, brokers, topic, 1, DeadLetterTopicConfig())
	})
}

// retryEnsure runs ensure until it succeeds, with the startup retry policy.
func retryEnsure(ctx context.Context, log *slog.Logger, ensure func(context.Context) error) error {
	var err error
	for attempt := 1; attempt <= ensureAttempts; attempt++ {
		tctx, cancel := context.WithTimeout(ctx, ensureTimeout)
		err = ensure(tctx)
		cancel()
		if err == nil {
			return nil
		}
		log.WarnContext(ctx, "kafka not ready", "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(ensureDelay):
		}
	}
	return err
}

// Admin inspects consumer groups. It is mainly for tests and tooling.
type Admin struct{ c *kgo.Client }

// NewAdmin connects an admin client.
func NewAdmin(brokers []string) (*Admin, error) {
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}
	return &Admin{c: c}, nil
}

// Close releases the client.
func (a *Admin) Close() { a.c.Close() }

// Committed returns how many records of topic the group has committed past the
// start of each partition (the sum of committed offsets), or 0 if none.
func (a *Admin) Committed(ctx context.Context, group, topic string) (int64, error) {
	offs, err := kadm.NewClient(a.c).FetchOffsets(ctx, group)
	if err != nil {
		return 0, fmt.Errorf("fetch offsets: %w", err)
	}
	var total int64
	offs.Each(func(o kadm.OffsetResponse) {
		if o.Topic == topic && o.Err == nil && o.At > 0 {
			total += o.At
		}
	})
	return total, nil
}

// EndOffsets returns how many records topic holds in total (the sum of its
// partitions' end offsets; exact for a topic that has never been trimmed). It is
// mainly for tests and tooling.
func EndOffsets(ctx context.Context, brokers []string, topic string) (int64, error) {
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return 0, fmt.Errorf("create kafka client: %w", err)
	}
	defer c.Close()
	ends, err := kadm.NewClient(c).ListEndOffsets(ctx, topic)
	if err != nil {
		return 0, fmt.Errorf("list end offsets: %w", err)
	}
	var total int64
	var firstErr error
	ends.Each(func(o kadm.ListedOffset) {
		if o.Err != nil && firstErr == nil {
			firstErr = o.Err
		}
		total += o.Offset
	})
	return total, firstErr
}
