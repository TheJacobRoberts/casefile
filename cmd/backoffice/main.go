// Command backoffice serves the analyst HTTP API over fraud cases.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/TheJacobRoberts/casefile/internal/audit"
	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/db"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
)

const (
	paymentsTopic   = kafka.TopicPaymentsEvents
	consumerGroup   = "backoffice-account-context"
	topicPartitions = 6
)

func main() {
	log := logging.New(os.Stdout, "backoffice")
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("backoffice stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	addr := config.String("HTTP_ADDR", ":8081")
	pool, err := db.Connect(ctx, config.String("DATABASE_URL", "postgres://casefile_app:casefile_app@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer pool.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	paymentCap := config.Int("ACCOUNT_PAYMENT_CAP", casework.DefaultPaymentCap)
	proj := casework.NewPaymentProjector(pool, log, reg, paymentCap)

	// The HTTP server and the consumer share the process and stop together: if
	// either returns, the other is cancelled and awaited.
	errc := make(chan error, 2)
	go func() {
		log.Info("backoffice listening", "addr", addr)
		errc <- httpserver.Run(ctx, addr, routes(pool, log, reg, paymentCap))
	}()
	go func() {
		// The API is already up: a Kafka outage delays only the projection. If the
		// topic cannot be ensured after all attempts, the process exits.
		if err := ensureTopic(ctx, log, brokers); err != nil {
			errc <- err
			return
		}
		log.Info("backoffice consuming", "topic", paymentsTopic, "group", consumerGroup)
		errc <- kafka.Consume(ctx, log, brokers, consumerGroup, paymentsTopic, proj.Handle)
	}()
	err = <-errc
	stop()
	if err2 := <-errc; err == nil {
		err = err2
	}
	return err
}

// routes serves the audit query API (its own context) beside casework's API.
// The more specific /v1/audit/ pattern wins over casework's catch-all.
func routes(pool *pgxpool.Pool, log *slog.Logger, reg *prometheus.Registry, paymentCap int) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v1/audit/", audit.NewPostgresHandler(pool, log))
	mux.Handle("/", casework.NewPostgresHandlerWithCap(pool, log, reg, paymentCap))
	return mux
}

// ensureTopic waits for the broker to come up, then creates the topic.
func ensureTopic(ctx context.Context, log *slog.Logger, brokers []string) error {
	var err error
	for attempt := 1; attempt <= 30; attempt++ {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = kafka.EnsureTopic(tctx, brokers, paymentsTopic, topicPartitions)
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
