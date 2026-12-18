package dlq_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/dlq"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func TestRestoreStripsOnlyDLQHeaders(t *testing.T) {
	in := &kgo.Record{Topic: "dlq", Key: []byte("k"), Value: []byte("v"), Headers: []kgo.RecordHeader{
		{Key: "traceparent", Value: []byte("tp")}, {Key: "dup", Value: []byte("1")}, {Key: "dup", Value: []byte("2")},
		{Key: kafka.HeaderSourceTopic, Value: []byte("payments.events")}, {Key: "dlq.traceparent", Value: []byte("x")},
	}}
	got := dlq.Restore(in, "payments.events")
	want := []kgo.RecordHeader{{Key: "traceparent", Value: []byte("tp")}, {Key: "dup", Value: []byte("1")}, {Key: "dup", Value: []byte("2")}}
	if got.Topic != "payments.events" || string(got.Key) != "k" || string(got.Value) != "v" || !reflect.DeepEqual(got.Headers, want) {
		t.Errorf("restored = %+v", got)
	}
}

func deadLetter(topic, group string, srcOffset, value string, key string) *kgo.Record {
	return &kgo.Record{Topic: topic, Key: []byte(key), Value: []byte(value), Headers: []kgo.RecordHeader{
		{Key: "traceparent", Value: []byte("00-aa-bb-01")},
		{Key: kafka.HeaderSourceTopic, Value: []byte("src")}, {Key: kafka.HeaderSourcePart, Value: []byte("0")},
		{Key: kafka.HeaderSourceOffset, Value: []byte(srcOffset)}, {Key: kafka.HeaderConsumerGroup, Value: []byte(group)},
		{Key: kafka.HeaderError, Value: []byte("poison: x")},
	}}
}

func readAll(t *testing.T, brokers []string, topic string, n int) []*kgo.Record {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out []*kgo.Record
	for len(out) < n && ctx.Err() == nil {
		cl.PollFetches(ctx).EachRecord(func(r *kgo.Record) { out = append(out, r) })
	}
	// Give an unexpected extra record the chance to show up.
	if len(out) == n {
		sctx, scancel := context.WithTimeout(context.Background(), time.Second)
		defer scancel()
		cl.PollFetches(sctx).EachRecord(func(r *kgo.Record) { out = append(out, r) })
	}
	return out
}

func TestReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	newTopics := func() (src, dead string) {
		src, dead = testsupport.Topic("replay.src"), testsupport.Topic("replay.dlq")
		for _, tp := range []string{src, dead} {
			if err := kafka.EnsureTopic(ctx, brokers, tp, 1); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	tests := []struct {
		name   string
		cfg    func(c *dlq.Config)
		values []string // replayed values, in order
		items  int
	}{
		{"all groups: a source record is published once", func(c *dlq.Config) {}, []string{"bad-7", "bad-9"}, 3},
		{"one group", func(c *dlq.Config) { c.Group = "scorer" }, []string{"bad-7", "bad-9"}, 2},
		{"other group", func(c *dlq.Config) { c.Group = "backoffice-account-context" }, []string{"bad-7"}, 1},
		{"one dead-letter offset", func(c *dlq.Config) { o := int64(2); c.Offset = &o }, []string{"bad-9"}, 1},
		{"default is a dry run: nothing published", func(c *dlq.Config) { c.Execute = false }, nil, 3},
		{"from-offset skips records already replayed", func(c *dlq.Config) { c.FromOffset = 2 }, []string{"bad-9"}, 1},
		{"nothing matches", func(c *dlq.Config) { c.Group = "nobody" }, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, dead := newTopics()
			seedTo := func() {
				cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
				if err != nil {
					t.Fatal(err)
				}
				defer cl.Close()
				recs := []*kgo.Record{
					deadLetter(dead, "scorer", "7", "bad-7", "acc-7"),
					deadLetter(dead, "backoffice-account-context", "7", "bad-7", "acc-7"),
					deadLetter(dead, "scorer", "9", "bad-9", "acc-9"),
				}
				for _, r := range recs { // point at this subtest's source topic
					for i := range r.Headers {
						if r.Headers[i].Key == kafka.HeaderSourceTopic {
							r.Headers[i].Value = []byte(src)
						}
					}
				}
				if err := cl.ProduceSync(ctx, recs...).FirstErr(); err != nil {
					t.Fatal(err)
				}
			}
			seedTo()
			// Execute is set here; cases clear it to show the default dry run.
			cfg := dlq.Config{Brokers: brokers, Topic: dead, AllowedTopics: []string{src}, Execute: true}
			tt.cfg(&cfg)
			res, err := dlq.Replay(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Items) != tt.items {
				t.Errorf("selected %d records, want %d", len(res.Items), tt.items)
			}
			if tt.values == nil {
				if got := readAll(t, brokers, src, 0); len(got) != 0 {
					t.Errorf("published %d records, want none", len(got))
				}
				return
			}
			got := readAll(t, brokers, src, len(tt.values))
			if len(got) != len(tt.values) {
				t.Fatalf("source topic holds %d records, want %d", len(got), len(tt.values))
			}
			for i, r := range got {
				if string(r.Value) != tt.values[i] {
					t.Errorf("record %d value = %q, want %q", i, r.Value, tt.values[i])
				}
				if want := []kgo.RecordHeader{{Key: "traceparent", Value: []byte("00-aa-bb-01")}}; !reflect.DeepEqual(r.Headers, want) {
					t.Errorf("record %d headers = %+v, want only the original ones", i, r.Headers)
				}
				if string(r.Key) != "acc-"+string(r.Value[len(r.Value)-1:]) {
					t.Errorf("record %d key = %q", i, r.Key)
				}
			}
		})
	}
}

func produceTo(t *testing.T, brokers []string, recs ...*kgo.Record) {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if err := cl.ProduceSync(context.Background(), recs...).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

// Records that may not be replayed stop the whole run before anything is
// published, even with -execute and even when other selected records are fine.
func TestReplayRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	mk := func() (src, dead string) {
		src, dead = testsupport.Topic("refuse.src"), testsupport.Topic("refuse.dlq")
		for _, tp := range []string{src, dead} {
			if err := kafka.EnsureTopic(ctx, brokers, tp, 1); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	withTopic := func(r *kgo.Record, topic string) *kgo.Record {
		for i := range r.Headers {
			if r.Headers[i].Key == kafka.HeaderSourceTopic {
				r.Headers[i].Value = []byte(topic)
			}
		}
		return r
	}
	t.Run("no source-topic header (a wrong -topic, e.g. a plain topic)", func(t *testing.T) {
		src, dead := mk()
		produceTo(t, brokers, &kgo.Record{Topic: dead, Key: []byte("k"), Value: []byte("not a dead letter")})
		res, err := dlq.Replay(ctx, dlq.Config{Brokers: brokers, Topic: dead, AllowedTopics: []string{src}, Execute: true})
		if !errors.Is(err, dlq.ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if len(res.Items) != 1 || res.Items[0].Refused == "" || res.Items[0].Published {
			t.Errorf("items = %+v", res.Items)
		}
		if got := readAll(t, brokers, src, 0); len(got) != 0 {
			t.Errorf("published %d records", len(got))
		}
	})
	t.Run("source topic not on the allowlist", func(t *testing.T) {
		src, dead := mk()
		produceTo(t, brokers, withTopic(deadLetter(dead, "scorer", "1", "ok", "acc-1"), src), withTopic(deadLetter(dead, "scorer", "2", "x", "acc-2"), "payments.events.other"))
		_, err := dlq.Replay(ctx, dlq.Config{Brokers: brokers, Topic: dead, AllowedTopics: []string{src}, Execute: true})
		if !errors.Is(err, dlq.ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if got := readAll(t, brokers, src, 0); len(got) != 0 {
			t.Errorf("the allowed record was published although another was refused: %d records", len(got))
		}
	})
	t.Run("the allowlist can be extended", func(t *testing.T) {
		src, dead := mk()
		other := testsupport.Topic("refuse.other")
		if err := kafka.EnsureTopic(ctx, brokers, other, 1); err != nil {
			t.Fatal(err)
		}
		produceTo(t, brokers, withTopic(deadLetter(dead, "scorer", "1", "ok", "acc-1"), other))
		if _, err := dlq.Replay(ctx, dlq.Config{Brokers: brokers, Topic: dead, AllowedTopics: []string{src, other}, Execute: true}); err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, brokers, other, 1); len(got) != 1 {
			t.Errorf("published %d records to the extra allowed topic, want 1", len(got))
		}
	})
	t.Run("the default allowlist is payments.events only", func(t *testing.T) {
		_, dead := mk()
		produceTo(t, brokers, deadLetter(dead, "scorer", "1", "x", "acc-1")) // source topic "src"
		if _, err := dlq.Replay(ctx, dlq.Config{Brokers: brokers, Topic: dead}); !errors.Is(err, dlq.ErrRefused) {
			t.Errorf("err = %v, want ErrRefused for source topic %q", err, "src")
		}
	})
}
