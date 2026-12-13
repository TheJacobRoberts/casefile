// Command ingest accepts payment events over HTTP and gRPC and publishes them to Kafka.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	ddbsdk "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/dynamodb"
	"github.com/TheJacobRoberts/casefile/internal/platform/grpcserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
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
	grpcAddr := config.String("GRPC_ADDR", ":9090")

	if err := ensureTopic(ctx, log, brokers); err != nil {
		return err
	}
	table := config.String("IDEMPOTENCY_TABLE", "idempotency")
	ddb, err := dynamodb.NewClient(ctx, config.String("DYNAMODB_ENDPOINT", "http://localhost:8000"), config.String("AWS_REGION", "us-east-1"))
	if err != nil {
		return err
	}
	if err := ensureTable(ctx, log, ddb, table); err != nil {
		return err
	}
	store := idempotency.NewDynamoStore(ddb, table, config.Duration("IDEMPOTENCY_TTL", 24*time.Hour))

	prod, err := kafka.NewProducer(brokers, paymentsTopic, config.Duration("PUBLISH_TIMEOUT", 5*time.Second))
	if err != nil {
		return err
	}
	defer prod.Close()

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	// One Service (and one registration of its metrics) serves both transports.
	svc := ingest.NewService(prod, store, log, reg)
	grpcSrv := grpcserver.New(reg)
	ingest.NewGRPCServer(svc, log).Register(grpcSrv)

	log.Info("ingest listening", "http_addr", addr, "grpc_addr", grpcAddr, "brokers", brokers, "topic", paymentsTopic)
	// If either server fails, cancel the other so the process exits.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return httpserver.Run(gctx, addr, ingest.NewHandler(svc, log, reg)) })
	g.Go(func() error { return grpcserver.Run(gctx, grpcAddr, grpcSrv) })
	return g.Wait()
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

// ensureTable waits for DynamoDB to come up, then creates the idempotency table.
func ensureTable(ctx context.Context, log *slog.Logger, c *ddbsdk.Client, table string) error {
	var err error
	for attempt := 1; attempt <= 30; attempt++ {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = dynamodb.EnsureTable(tctx, c, table, idempotency.HashKey, idempotency.TTLAttribute)
		cancel()
		if err == nil {
			return nil
		}
		log.Warn("dynamodb not ready", "attempt", attempt, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return err
}
