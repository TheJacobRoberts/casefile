// Command dlq-replay re-publishes dead-lettered records to their source topic
// once the cause is fixed. See docs/runbooks/dead-letter-queue.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/TheJacobRoberts/casefile/internal/dlq"
	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "dlq-replay:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("dlq-replay", flag.ContinueOnError)
	var (
		brokers = fs.String("brokers", strings.Join(config.List("KAFKA_BROKERS", []string{"localhost:9092"}), ","), "Kafka brokers (env KAFKA_BROKERS)")
		topic   = fs.String("topic", kafka.TopicPaymentsDLQ, "dead-letter topic to read")
		group   = fs.String("group", "", "replay only records dead-lettered by this consumer group (default: every group)")
		offset  = fs.Int64("offset", -1, "replay only the record at this offset of the dead-letter topic (default: all)")
		part    = fs.Int("partition", 0, "dead-letter partition for -offset")
		from    = fs.Int64("from-offset", 0, "replay only records at this dead-letter offset or later, applied to every partition of the dead-letter topic (skips records already replayed)")
		allow   = fs.String("allow-topic", "", "extra source topic(s), comma separated, a record may be replayed to (always allowed: payments.events)")
		execute = fs.Bool("execute", false, "publish the selected records; without it the tool only lists them (dry run)")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := dlq.Config{Brokers: strings.Split(*brokers, ","), Topic: *topic, Group: *group, Partition: int32(*part), FromOffset: *from, Execute: *execute, AllowedTopics: allowed(*allow)} //nolint:gosec // small flag value
	if *offset >= 0 {
		cfg.Offset = offset
	}
	res, err := dlq.Replay(ctx, cfg)
	for _, it := range res.Items {
		state := "would replay"
		switch {
		case it.Refused != "":
			state = "REFUSED: " + it.Refused
		case it.Duplicate:
			state = "skip (same source record already selected)"
		case it.Published:
			state = "replayed"
		case *execute:
			state = "not replayed"
		}
		fmt.Printf("dlq %d/%d group=%s key=%q -> %s: %s (error: %s)\n", it.DLQPartition, it.DLQOffset, it.Group, it.Key, it.Target, state, it.Error)
	}
	if err != nil {
		return err
	}
	verb := "replayed"
	if !*execute {
		verb = "DRY RUN: would replay"
		defer fmt.Println("nothing was published; add -execute to publish")
	}
	fmt.Printf("%s %d record(s) from %d selected\n", verb, res.Published(), len(res.Items))
	return nil
}

// allowed returns the replay allowlist: payments.events plus any extra topics.
func allowed(extra string) []string {
	out := append([]string(nil), dlq.DefaultAllowedTopics...)
	for _, t := range strings.Split(extra, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}
