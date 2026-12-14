// Command outbox-relay publishes unpublished transactional-outbox rows to Kafka,
// in id order and keyed by the row's key, and marks them published. Delivery is
// at least once. Run one instance; a second waits as a standby (see
// outbox.Relay).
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

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/db"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry"
)

const topicPartitions = 6

func main() {
	log := logging.New(os.Stdout, "outbox-relay")
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("outbox relay stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.Setup(ctx, "outbox-relay")
	if err != nil {
		return err
	}
	defer func() { _ = shutdownTracing(ctx) }()

	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	addr := config.String("HTTP_ADDR", ":8083")

	pool, err := db.Connect(ctx, config.String("DATABASE_URL", "postgres://casefile_app:casefile_app@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := kafka.EnsureTopics(ctx, log, brokers, topicPartitions, kafka.TopicCasesEvents, kafka.TopicActionsEvents); err != nil {
		return err
	}
	// The dead-letter topic is created here too so its size can be reported
	// before any consumer has dead-lettered anything.
	for _, dlq := range []string{kafka.TopicPaymentsDLQ, kafka.TopicCasesDLQ} {
		if err := kafka.EnsureDeadLetterTopic(ctx, log, brokers, dlq); err != nil {
			return err
		}
	}
	// The producer has no default topic: every row names its own.
	prod, err := kafka.NewProducer(brokers, "", config.Duration("PUBLISH_TIMEOUT", 5*time.Second))
	if err != nil {
		return err
	}
	defer prod.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	relay := outbox.NewRelay(pool, prod, log, reg, config.Int("BATCH_SIZE", 100), config.Duration("POLL_INTERVAL", 500*time.Millisecond))

	// Consumer lag is measured here, not in the consumers, so it is still
	// reported (and growing) when a consumer is down. Standby relays run their
	// own monitor too, so each instance reports the same lag; when summing
	// partitions, take max by (group, topic, partition) across instances first.
	lag, err := kafka.NewLagMonitor(reg, brokers, config.String("LAG_TOPIC", kafka.TopicPaymentsEvents),
		config.List("LAG_GROUPS", []string{"scorer", "backoffice-account-context"})...)
	if err != nil {
		return err
	}
	defer lag.Close()
	// cases.events is watched too, for the triage agent's group.
	lag.AlsoWatch(config.String("LAG_CASES_TOPIC", kafka.TopicCasesEvents), config.List("LAG_CASES_GROUPS", []string{"triage-agent"})...)
	lag.WatchSize(reg, kafka.TopicPaymentsDLQ, kafka.TopicCasesDLQ)
	go lag.Run(ctx, log, config.Duration("LAG_POLL_INTERVAL", 5*time.Second))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	errc := make(chan error, 2)
	go func() { errc <- httpserver.Run(ctx, addr, httpserver.Instrument(reg, mux)) }()
	go func() { errc <- relay.RunWithRetry(ctx, 2*time.Second) }()
	err = <-errc
	stop()
	return err
}
