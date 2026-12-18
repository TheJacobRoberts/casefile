package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

func TestMain(m *testing.M) { testsupport.Main(m) }

func count(t *testing.T, brokers []string, topic string) int {
	t.Helper()
	n, err := kafka.EndOffsets(context.Background(), brokers, topic)
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// The command line is a dry run unless -execute is given, and a -topic that is
// not a dead-letter topic is refused rather than copied into payments.events.
func TestCommandIsDryRunByDefaultAndRefusesWrongTopic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test needs Docker")
	}
	brokers := testsupport.Redpanda(t)
	ctx := context.Background()
	dead, plain := testsupport.Topic("cmd.dlq"), testsupport.Topic("cmd.plain")
	// A unique source topic: the broker is shared and -execute leaves a record.
	src := testsupport.Topic("cmd.src")
	for _, tp := range []string{src, dead, plain} {
		if err := kafka.EnsureTopic(ctx, brokers, tp, 1); err != nil {
			t.Fatal(err)
		}
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	hdr := func(k, v string) kgo.RecordHeader { return kgo.RecordHeader{Key: k, Value: []byte(v)} }
	err = cl.ProduceSync(ctx,
		&kgo.Record{Topic: dead, Key: []byte("k"), Value: []byte("bad"), Headers: []kgo.RecordHeader{
			hdr(kafka.HeaderSourceTopic, src), hdr(kafka.HeaderSourcePart, "0"), hdr(kafka.HeaderSourceOffset, "0"), hdr(kafka.HeaderConsumerGroup, "scorer")}},
		&kgo.Record{Topic: plain, Key: []byte("k"), Value: []byte("an ordinary record")},
	).FirstErr()
	if err != nil {
		t.Fatal(err)
	}
	b := strings.Join(brokers, ",")

	if err := run([]string{"-brokers", b, "-topic", dead, "-allow-topic", src}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, brokers, src); n != 0 {
		t.Fatalf("default run published %d records, want a dry run", n)
	}
	err = run([]string{"-brokers", b, "-topic", plain, "-allow-topic", src, "-execute"})
	if err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("wrong topic: err = %v, want a refusal", err)
	}
	if n := count(t, brokers, src); n != 0 {
		t.Fatalf("wrong topic copied %d records into the source topic", n)
	}
	deadline := time.Now().Add(20 * time.Second)
	if err := run([]string{"-brokers", b, "-topic", dead, "-allow-topic", src, "-execute"}); err != nil {
		t.Fatal(err)
	}
	for count(t, brokers, src) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("-execute did not publish")
		}
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // poll interval of a deadline loop
	}
}
