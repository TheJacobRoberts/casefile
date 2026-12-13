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

	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	addr := config.String("HTTP_ADDR", ":8082")
	rule := scoring.CardTestingFromEnv()

	pool, err := db.Connect(ctx, config.String("DATABASE_URL", "postgres://casefile:casefile@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}

	rdb := redis.NewClient(&redis.Options{Addr: config.String("REDIS_ADDR", "localhost:6379")})
	defer func() { _ = rdb.Close() }()

	if err := ensureTopic(ctx, log, brokers); err != nil {
		return err
	}

	proc := &scoring.Processor{
		Rule:     rule,
		Velocity: scoring.NewRedisVelocity(rdb),
		Cases:    scoring.NewPostgresCases(pool),
		Log:      log,
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	errc := make(chan error, 2)
	go func() { errc <- httpserver.Run(ctx, addr, mux) }()
	go func() {
		log.Info("scorer consuming", "topic", paymentsTopic, "group", consumerGroup, "rule", rule)
		errc <- kafka.Consume(ctx, log, brokers, consumerGroup, paymentsTopic, proc.Handle)
	}()
	err = <-errc
	stop()
	return err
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
