// Package dlq replays dead-lettered records back to their source topic.
package dlq

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
)

// ErrRefused is returned (wrapped) when any selected record may not be
// replayed. Nothing is published in that case.
var ErrRefused = errors.New("refusing to replay")

// DefaultAllowedTopics are the topics a record may be replayed to when Config
// does not say otherwise.
var DefaultAllowedTopics = []string{kafka.TopicPaymentsEvents}

// Config selects what to replay. The zero Execute is a dry run: nothing is
// published unless Execute is set.
type Config struct {
	Brokers []string
	// Topic is the dead-letter topic (default kafka.TopicPaymentsDLQ).
	Topic string
	// AllowedTopics lists the source topics a record may be replayed to
	// (default DefaultAllowedTopics). A record whose dlq.source-topic is missing
	// or not listed is refused, which stops the whole replay before anything is
	// published, so pointing Topic at the wrong topic cannot copy it elsewhere.
	AllowedTopics []string
	// Group, if set, replays only records dead-lettered by that consumer group.
	Group string
	// Offset, if non-nil, replays only the record at that offset of the
	// dead-letter topic's partition Partition.
	Offset    *int64
	Partition int32
	// FromOffset replays only records at this dead-letter offset or later; the
	// same offset applies to every partition. A replayed record that is still bad is dead-lettered
	// again at a later offset, so after a replay set FromOffset past the
	// previous end to replay only what is new.
	FromOffset int64
	// Execute publishes the selected records. Without it the tool only lists.
	Execute        bool
	PublishTimeout time.Duration
}

// Item is one record selected for replay.
type Item struct {
	DLQPartition int32
	DLQOffset    int64
	Group        string
	Error        string
	// Target is the topic it is (or would be) published to; empty if refused.
	Target string
	Key    []byte
	// Duplicate is true when another selected record is the same source record
	// (the same topic, partition and offset dead-lettered by another group); it
	// is not published again.
	Duplicate bool
	Published bool
	// Refused says why the record may not be replayed ("" if it may).
	Refused string
}

// Result lists the selected records in dead-letter order.
type Result struct{ Items []Item }

// Published counts the records actually (or, in a dry run, that would be) sent.
func (r Result) Published() int {
	n := 0
	for _, it := range r.Items {
		if !it.Duplicate && it.Refused == "" {
			n++
		}
	}
	return n
}

// Restore returns the record as it was before dead-lettering: the original key,
// value and headers, with every dlq.* header removed, aimed at target.
func Restore(dl *kgo.Record, target string) *kgo.Record {
	out := &kgo.Record{Topic: target, Key: dl.Key, Value: dl.Value}
	for _, h := range dl.Headers {
		if strings.HasPrefix(h.Key, kafka.HeaderPrefix) {
			continue
		}
		out.Headers = append(out.Headers, kgo.RecordHeader{Key: h.Key, Value: h.Value})
	}
	return out
}

func header(rec *kgo.Record, key string) string {
	for _, h := range rec.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// Replay reads the dead-letter topic as it is now, selects records by cfg and,
// only if cfg.Execute is set, publishes each to its source topic with the
// original key, value and headers. A source record that was dead-lettered by
// several groups is published once. If any selected record is refused (no
// dlq.source-topic header, or a source topic not in AllowedTopics) nothing is
// published and the error wraps ErrRefused; the Result still lists everything.
//
// Replaying is safe to repeat because consumers dedupe on event_id; a record
// that is still malformed is simply dead-lettered again, as a new DLQ record.
func Replay(ctx context.Context, cfg Config) (Result, error) {
	if cfg.Topic == "" {
		cfg.Topic = kafka.TopicPaymentsDLQ
	}
	if len(cfg.AllowedTopics) == 0 {
		cfg.AllowedTopics = DefaultAllowedTopics
	}
	if cfg.PublishTimeout == 0 {
		cfg.PublishTimeout = 10 * time.Second
	}
	recs, err := readAll(ctx, cfg.Brokers, cfg.Topic)
	if err != nil {
		return Result{}, err
	}
	var res Result
	seen := map[string]bool{}
	var selected []*kgo.Record
	refused := 0
	for _, rec := range recs {
		g := header(rec, kafka.HeaderConsumerGroup)
		if cfg.Group != "" && g != cfg.Group {
			continue
		}
		if cfg.Offset != nil && (rec.Partition != cfg.Partition || rec.Offset != *cfg.Offset) {
			continue
		}
		if rec.Offset < cfg.FromOffset {
			continue
		}
		it := Item{DLQPartition: rec.Partition, DLQOffset: rec.Offset, Group: g, Error: header(rec, kafka.HeaderError), Key: rec.Key}
		target := header(rec, kafka.HeaderSourceTopic)
		switch {
		case target == "":
			it.Refused = "no " + kafka.HeaderSourceTopic + " header"
		case !slices.Contains(cfg.AllowedTopics, target):
			it.Refused = fmt.Sprintf("source topic %q is not allowed (allowed: %s)", target, strings.Join(cfg.AllowedTopics, ", "))
		default:
			it.Target = target
			src := fmt.Sprintf("%s/%s/%s", target, header(rec, kafka.HeaderSourcePart), header(rec, kafka.HeaderSourceOffset))
			it.Duplicate = header(rec, kafka.HeaderSourceOffset) != "" && seen[src]
			seen[src] = true
		}
		if it.Refused != "" {
			refused++
		}
		res.Items = append(res.Items, it)
		selected = append(selected, rec)
	}
	if refused > 0 {
		return res, fmt.Errorf("%w: %d of %d selected records (nothing published)", ErrRefused, refused, len(res.Items))
	}
	if !cfg.Execute {
		return res, nil
	}
	prod, err := kafka.NewProducer(cfg.Brokers, "", cfg.PublishTimeout)
	if err != nil {
		return res, err
	}
	defer prod.Close()
	for i, rec := range selected {
		it := &res.Items[i]
		if it.Duplicate {
			continue
		}
		if err := prod.PublishRecord(ctx, Restore(rec, it.Target), ""); err != nil {
			return res, fmt.Errorf("replay dlq offset %d: %w", it.DLQOffset, err)
		}
		it.Published = true
	}
	return res, nil
}

// readAll returns every record the dead-letter topic holds now.
func readAll(ctx context.Context, brokers []string, topic string) ([]*kgo.Record, error) {
	c, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}
	defer c.Close()
	adm := kadm.NewClient(c)
	ends, err := adm.ListEndOffsets(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("list end offsets: %w", err)
	}
	if err := ends.Error(); err != nil {
		return nil, fmt.Errorf("dead-letter topic %s: %w", topic, err)
	}
	starts, err := adm.ListStartOffsets(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("list start offsets: %w", err)
	}
	// pending[p] is the offset of the last record to read on partition p.
	pending := map[int32]int64{}
	ends.Each(func(o kadm.ListedOffset) {
		from := int64(0)
		if s, ok := starts.Lookup(topic, o.Partition); ok {
			from = s.Offset
		}
		if o.Offset > from {
			pending[o.Partition] = o.Offset - 1
		}
	})
	var out []*kgo.Record
	for len(pending) > 0 {
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		fetches := c.PollFetches(pctx)
		timedOut := pctx.Err() != nil
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if timedOut && fetches.NumRecords() == 0 {
			return nil, errors.New("timed out reading the dead-letter topic")
		}
		if err := fetches.Err0(); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("read dead-letter topic: %w", err)
		}
		fetches.EachRecord(func(rec *kgo.Record) {
			last, ok := pending[rec.Partition]
			if !ok {
				return
			}
			out = append(out, rec)
			if rec.Offset >= last {
				delete(pending, rec.Partition)
			}
		})
	}
	return out, nil
}
