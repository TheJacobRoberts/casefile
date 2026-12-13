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

	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	addr := config.String("HTTP_ADDR", ":8083")

	pool, err := db.Connect(ctx, config.String("DATABASE_URL", "postgres://casefile_app:casefile_app@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := ensureTopic(ctx, log, brokers); err != nil {
		return err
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

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	errc := make(chan error, 2)
	go func() { errc <- httpserver.Run(ctx, addr, mux) }()
	go func() { errc <- relay.Run(ctx) }()
	err = <-errc
	stop()
	return err
}

// ensureTopic waits for the broker to come up, then creates the topics the outbox
// publishes to (cases.events and actions.events).
func ensureTopic(ctx context.Context, log *slog.Logger, brokers []string) error {
	var err error
	for attempt := 1; attempt <= 30; attempt++ {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		for _, topic := range []string{kafka.TopicCasesEvents, kafka.TopicActionsEvents} {
			if err = kafka.EnsureTopic(tctx, brokers, topic, topicPartitions); err != nil {
				break
			}
		}
		cancel()
		if err == nil {
			return nil
		}
		log.Warn("kafka not ready", "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return err
}
