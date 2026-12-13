// Command backoffice serves the analyst HTTP API over fraud cases.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/db"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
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
	pool, err := db.Connect(ctx, config.String("DATABASE_URL", "postgres://casefile:casefile@localhost:5432/casefile"))
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	log.Info("backoffice listening", "addr", addr)
	return httpserver.Run(ctx, addr, casework.NewHandler(casework.NewPostgresReader(pool), log, reg))
}
