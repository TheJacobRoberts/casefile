// Command scorer consumes payment events, applies the fraud rules and opens cases.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/redis/go-redis/v9"

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/db"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

const (
	paymentsTopic   = "payments.events"
	consumerGroup   = "scorer"
	topicPartitions = 6
)

func main() {
	log := logging.New(os.Stdout, "scorer")
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("scorer stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.Setup(ctx, "scorer")
	if err != nil {
		return err
	}
	defer func() { _ = shutdownTracing(ctx) }()

	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	addr := config.String("HTTP_ADDR", ":8082")
	// COMMIT_BATCH: records per offset commit (1 commits after every record).
	// Zero, negative or non-numeric values silently become the default, 100.
	commitBatch := config.Int("COMMIT_BATCH", 100)
	ruleSet := rules.FromEnv()

	for name, ok := range map[string]bool{
		rules.CardTestingName:   ruleSet.CardTesting.Enabled(),
		rules.DeviceSharingName: ruleSet.DeviceSharing.Enabled(),
		rules.VelocityBurstName: ruleSet.VelocityBurst.Enabled(),
	} {
		if !ok {
			log.Warn("rule is DISABLED: its thresholds are unusable (check the env, e.g. the short window must be shorter than the baseline window)", "rule", name, "rules", ruleSet)
		}
	}

	pool, err := db.Connect(ctx, config.String("DATABASE_URL", "postgres://casefile_app:casefile_app@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer pool.Close()

	rdb := redis.NewClient(&redis.Options{Addr: config.String("REDIS_ADDR", "localhost:6379")})
	defer func() { _ = rdb.Close() }()

	if err := kafka.EnsureTopics(ctx, log, brokers, topicPartitions, paymentsTopic); err != nil {
		return err
	}
	if err := kafka.EnsureDeadLetterTopic(ctx, log, brokers, kafka.TopicPaymentsDLQ); err != nil {
		return err
	}

	// Dedupe records live as long as ingest's idempotency keys.
	idempotencyTTL := config.Duration("IDEMPOTENCY_TTL", 24*time.Hour)
	cases := scoring.NewPostgresCases(pool, idempotencyTTL)
	go pruneProcessedEvents(ctx, log, cases)

	proc := &scoring.Processor{
		Rules:    ruleSet,
		Velocity: scoring.NewRedisVelocity(rdb).WithFirstSeenTTL(idempotencyTTL),
		Cases:    cases,
		Log:      log,
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	proc.Metrics = scoring.NewMetrics(reg)
	consumerMetrics := kafka.NewConsumerMetrics(reg)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	errc := make(chan error, 2)
	go func() { errc <- httpserver.Run(ctx, addr, httpserver.Instrument(reg, mux)) }()
	go func() {
		log.Info("scorer consuming", "topic", paymentsTopic, "group", consumerGroup, "rules", ruleSet, "commit_batch", commitBatch)
		errc <- kafka.Consume(ctx, log, brokers, consumerGroup, paymentsTopic, proc.Handle,
			kafka.WithDeadLetterTopic(kafka.TopicPaymentsDLQ), kafka.WithMetrics(consumerMetrics),
			kafka.WithBatchedCommits(commitBatch))
	}()
	err = <-errc
	stop()
	return err
}

// pruneProcessedEvents deletes expired dedupe records now and then. Expired
// records are ignored on read, so this only bounds table size.
func pruneProcessedEvents(ctx context.Context, log *slog.Logger, cases *scoring.PostgresCases) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := cases.PruneProcessedEvents(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Warn("prune processed events failed", "error", err)
		} else if n > 0 {
			log.Info("pruned processed events", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
