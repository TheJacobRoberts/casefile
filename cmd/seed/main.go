// Command seed fills a running stack with synthetic data through the ingest
// API: background payment traffic and named attack scenarios. See docs/design/testing.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
	"github.com/TheJacobRoberts/casefile/internal/platform/devusers"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
	"github.com/TheJacobRoberts/casefile/internal/seed"
)

const paymentsTopic = "payments.events"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rs := rules.FromEnv()
	rule := &rs.CardTesting
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	var (
		ingestURL     = fs.String("ingest-url", config.String("INGEST_URL", "http://localhost:8080"), "ingest HTTP base URL (env INGEST_URL)")
		backofficeURL = fs.String("backoffice-url", config.String("BACKOFFICE_URL", "http://localhost:8081"), "backoffice base URL, used to confirm scenario cases; empty skips the check (env BACKOFFICE_URL)")
		boToken       = fs.String("backoffice-token", config.String("BACKOFFICE_TOKEN", devusers.Analyst1.Token), "bearer token for the backoffice; defaults to the DEVELOPMENT analyst token that Compose loads (env BACKOFFICE_TOKEN)")
		accounts      = fs.Int("accounts", 20, "number of synthetic accounts the background traffic uses")
		rate          = fs.Float64("rate", 5, "background payments per second")
		duration      = fs.Duration("duration", 0, "send background traffic for this long, e.g. 30s; 0 sends none")
		scenario      = fs.String("scenario", "", "named scenario to replay: "+strings.Join(seed.Names(), ", "))
		malformed     = fs.Bool("malformed-event", false, "publish one malformed event to payments.events; both consumers dead-letter it (see warning)")
		brokers       = fs.String("brokers", strings.Join(config.List("KAFKA_BROKERS", []string{"localhost:9092"}), ","), "Kafka brokers, only for -malformed-event (env KAFKA_BROKERS)")
		wait          = fs.Duration("wait", 30*time.Second, "how long a scenario waits for its case to appear")
	)
	fs.IntVar(&rule.MinCount, "cardtest-min-count", rule.MinCount, "card-testing payments needed (env CARDTEST_MIN_COUNT; match the scorer)")
	fs.Int64Var(&rule.MaxAmountMinor, "cardtest-max-amount-minor", rule.MaxAmountMinor, "largest amount counted as small (env CARDTEST_MAX_AMOUNT_MINOR; match the scorer)")
	fs.DurationVar(&rule.Window, "cardtest-window", rule.Window, "card-testing window (env CARDTEST_WINDOW; match the scorer)")
	fs.IntVar(&rs.DeviceSharing.MaxDevices, "device-max-devices", rs.DeviceSharing.MaxDevices, "distinct devices allowed per account (env DEVICE_MAX_DEVICES; match the scorer)")
	fs.DurationVar(&rs.DeviceSharing.Window, "device-window", rs.DeviceSharing.Window, "device-sharing window (env DEVICE_WINDOW; match the scorer)")
	fs.IntVar(&rs.VelocityBurst.MinCount, "burst-min-count", rs.VelocityBurst.MinCount, "payments in the short window needed for a burst (env BURST_MIN_COUNT; match the scorer)")
	fs.DurationVar(&rs.VelocityBurst.ShortWindow, "burst-short-window", rs.VelocityBurst.ShortWindow, "burst short window (env BURST_SHORT_WINDOW; match the scorer)")
	fs.DurationVar(&rs.VelocityBurst.BaselineWindow, "burst-baseline-window", rs.VelocityBurst.BaselineWindow, "burst baseline window (env BURST_BASELINE_WINDOW; match the scorer)")
	fs.Float64Var(&rs.VelocityBurst.Factor, "burst-factor", rs.VelocityBurst.Factor, "burst rate factor (env BURST_FACTOR; match the scorer)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	if *duration <= 0 && *scenario == "" && !*malformed {
		fs.Usage()
		return fmt.Errorf("nothing to do: set -duration, -scenario or -malformed-event")
	}

	runID := fmt.Sprintf("%d", time.Now().UnixMilli())
	client := seed.NewClient(*ingestURL, runID)

	if *duration > 0 {
		bg := seed.Background{
			Accounts:       seed.Accounts(*accounts),
			Rate:           *rate,
			Duration:       *duration,
			MinAmountMinor: max(1000, rule.MaxAmountMinor+1),
		}
		bg.MaxAmountMinor = bg.MinAmountMinor + 50000
		if perShort := *rate / float64(*accounts) * rs.VelocityBurst.ShortWindow.Seconds(); rs.VelocityBurst.Enabled() && perShort*2 >= float64(rs.VelocityBurst.MinCount) {
			fmt.Fprintf(os.Stderr, "warning: about %.0f payments per account per %s is near the velocity-burst floor of %d; background traffic may open velocity_burst cases\n", perShort, rs.VelocityBurst.ShortWindow, rs.VelocityBurst.MinCount)
		}
		fmt.Printf("background: %.1f payments/s over %d accounts for %s\n", *rate, *accounts, *duration)
		n, err := bg.Run(ctx, client)
		fmt.Printf("background: %d payments accepted\n", n)
		if err != nil {
			return err
		}
	}

	if *scenario != "" {
		sc, ok := seed.Lookup(*scenario)
		if !ok {
			return fmt.Errorf("unknown scenario %q (have: %s)", *scenario, strings.Join(seed.Names(), ", "))
		}
		env := seed.Env{Client: client, Rules: rs, BackofficeURL: *backofficeURL, BackofficeToken: *boToken, WaitTimeout: *wait, Out: os.Stdout}
		if err := sc(ctx, env); err != nil {
			return fmt.Errorf("scenario %s: %w", *scenario, err)
		}
	}

	if *malformed {
		fmt.Fprintln(os.Stderr, seed.MalformedWarning)
		if err := seed.PublishMalformed(ctx, strings.Split(*brokers, ","), paymentsTopic); err != nil {
			return err
		}
		fmt.Println("malformed: published 1 malformed event to", paymentsTopic)
	}
	return nil
}
