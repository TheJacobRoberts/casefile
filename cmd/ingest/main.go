// Command ingest accepts payment events over HTTP and publishes them to Kafka.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
)

const (
	paymentsTopic   = "payments.events"
	topicPartitions = 6
)

func main() {
	log := logging.New(os.Stdout, "ingest")
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("ingest stopped", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	addr := config.String("HTTP_ADDR", ":8080")

	if err := ensureTopic(ctx, log, brokers); err != nil {
		return err
	}
	prod, err := kafka.NewProducer(brokers, paymentsTopic, config.Duration("PUBLISH_TIMEOUT", 5*time.Second))
	if err != nil {
		return err
	}
	defer prod.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	log.Info("ingest listening", "addr", addr, "brokers", brokers, "topic", paymentsTopic)
	return httpserver.Run(ctx, addr, ingest.NewHandler(prod, log, reg))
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
