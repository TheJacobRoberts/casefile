// Command triage-agent consumes case-created events from cases.events and writes
// an AI recommendation for each case through the backoffice API, under its own
// agent identity. It only reads and advises; the backoffice refuses its
// credential on every action endpoint.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry"
	"github.com/TheJacobRoberts/casefile/internal/triage"
	"github.com/TheJacobRoberts/casefile/internal/triage/claude"
)

const (
	consumerGroup   = "triage-agent"
	topicPartitions = 6
)

func main() {
	log := logging.New(os.Stdout, "triage-agent")
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("triage agent stopped", "error", err)
		os.Exit(1)
	}
}

// newModel picks the model by name: "claude" is the Claude adapter (it needs
// ANTHROPIC_API_KEY, read here and nowhere else, and optionally CLAUDE_MODEL,
// CLAUDE_EFFORT and CLAUDE_FALLBACKS=off); the default "stub" is deterministic and
// needs no key; the other stubs misbehave on purpose, for demos of the guardrails.
// getenv is os.Getenv, a parameter so tests need no environment.
func newModel(name string, getenv func(string) string, log *slog.Logger) (triage.Model, error) {
	switch name {
	case "claude":
		opts := claude.Options{
			APIKey: getenv("ANTHROPIC_API_KEY"), Model: getenv("CLAUDE_MODEL"), Effort: getenv("CLAUDE_EFFORT"),
			DisableFallbacks: strings.EqualFold(getenv("CLAUDE_FALLBACKS"), "off"), Log: log,
		}
		m, err := claude.New(opts)
		if err != nil {
			return nil, err
		}
		// Config has no key.
		log.Info("claude model configured", "config", m.Config())
		return m, nil
	case "stub":
		return triage.StubModel{}, nil
	case "stub-invalid":
		return triage.MisbehavingStub{Mode: triage.ModeInvalid}, nil
	case "stub-unknown-evidence":
		return triage.MisbehavingStub{Mode: triage.ModeUnknownEvidence}, nil
	case "stub-loop":
		return triage.MisbehavingStub{Mode: triage.ModeLoop}, nil
	case "stub-hang":
		return triage.MisbehavingStub{Mode: triage.ModeHang}, nil
	default:
		return nil, fmt.Errorf("unknown TRIAGE_MODEL %q (stub, claude, stub-invalid, stub-unknown-evidence, stub-loop or stub-hang)", name)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.Setup(ctx, "triage-agent")
	if err != nil {
		return err
	}
	defer func() { _ = shutdownTracing(ctx) }()

	brokers := config.List("KAFKA_BROKERS", []string{"localhost:9092"})
	addr := config.String("HTTP_ADDR", ":8084")
	model, err := newModel(config.String("TRIAGE_MODEL", "stub"), os.Getenv, log)
	if err != nil {
		return err
	}
	// DEVELOPMENT ONLY default: the public dev token of the agent fixture user.
	token := config.String("AGENT_TOKEN", devusers.TriageAgent.Token)

	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	agent := &triage.Agent{
		Model: model,
		API:   triage.NewClient(config.String("BACKOFFICE_URL", "http://localhost:8081"), token),
		Log:   log,
		Limits: triage.Limits{
			MaxToolCalls: config.Int("MAX_TOOL_CALLS", triage.DefaultMaxToolCalls),
			MaxTokens:    config.Int("MAX_CASE_TOKENS", triage.DefaultMaxTokens),
			Timeout:      config.Duration("CASE_TIMEOUT", triage.DefaultTimeout),
		},
		Metrics: triage.NewMetrics(reg),
	}
	agent.Metrics.InitModel(model.Name())
	consumerMetrics := kafka.NewConsumerMetrics(reg)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))

	errc := make(chan error, 2)
	go func() { errc <- httpserver.Run(ctx, addr, httpserver.Instrument(reg, mux)) }()
	go func() {
		// The outbox relay creates cases.events too; whoever starts first wins.
		if err := kafka.EnsureTopics(ctx, log, brokers, topicPartitions, kafka.TopicCasesEvents); err != nil {
			errc <- err
			return
		}
		if err := kafka.EnsureDeadLetterTopic(ctx, log, brokers, kafka.TopicCasesDLQ); err != nil {
			errc <- err
			return
		}
		log.Info("triage agent consuming", "limits", agent.Limits, "topic", kafka.TopicCasesEvents, "group", consumerGroup, "model", model.Name(), "prompt_version", triage.PromptVersion)
		errc <- kafka.Consume(ctx, log, brokers, consumerGroup, kafka.TopicCasesEvents, agent.Handler(),
			kafka.WithDeadLetterTopic(kafka.TopicCasesDLQ), kafka.WithMetrics(consumerMetrics))
	}()
	err = <-errc
	stop()
	return err
}
