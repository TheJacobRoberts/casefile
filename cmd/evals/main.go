// Command evals runs the triage agent's golden cases (evals/) through the real
// agent loop and guardrails and prints the five metrics: verdict accuracy,
// schema-valid rate, invented-evidence rate, tool calls per case and cost per
// case. It exits non-zero below the configured thresholds and writes a JSON
// report. See evals/README.md.
//
//	-model stub       the deterministic stub, all cases (what CI runs)
//	-model recorded   replays evals/recordings, no network (what CI runs)
//	-model claude     the real adapter: needs ANTHROPIC_API_KEY, spends money,
//	                  runs at most -max-cases (15) cases; -record saves the turns
//
// Exit codes: 0 all thresholds met; 1 a threshold missed or a case errored;
// 2 the run could not be done (bad flags, no key, stale or diverged recordings,
// a stopped run).
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/TheJacobRoberts/casefile/evals"
	"github.com/TheJacobRoberts/casefile/internal/triage"
	"github.com/TheJacobRoberts/casefile/internal/triage/claude"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv))
}

const (
	exitOK       = 0
	exitMissed   = 1
	exitCannotDo = 2
)

func run(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("evals", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		model      = fs.String("model", "stub", "stub, recorded or claude")
		cases      = fs.String("cases", "", "comma-separated case IDs (default: the mode's own selection)")
		maxCases   = fs.Int("max-cases", 0, "cap on cases run (claude: default 15)")
		allowLarge = fs.Bool("allow-large-run", false, "let -model claude run more than 15 cases")
		record     = fs.Bool("record", false, "with -model claude: save each case's model turns to -recordings")
		recordings = fs.String("recordings", "evals/recordings", "directory of recordings")
		report     = fs.String("report", "", `JSON report path (default evals/results/<model>-<time>.json; "none" writes none)`)
		thrFile    = fs.String("thresholds", "", "JSON file of thresholds per model, instead of the built-in evals/thresholds.json")
		budget     = fs.Float64("budget-usd", 1.50, "with -model claude: stop the run once this much is spent")
		claudeName = fs.String("claude-model", claude.DefaultModel, "with -model claude: the model")
		effort     = fs.String("effort", claude.DefaultEffort, "with -model claude: output_config.effort")
		attempts   = fs.Int("attempts", 2, "tries per case when a model call fails transiently")

		minAcc    = fs.Float64("min-accuracy", 0, "override: minimum verdict accuracy")
		minFirst  = fs.Float64("min-schema-first-try", 0, "override: minimum schema-valid rate on the first try")
		minFinal  = fs.Float64("min-schema-after-retry", 0, "override: minimum schema-valid rate after the retry")
		maxInv    = fs.Float64("max-invented-evidence", 0, "override: maximum invented-evidence rate")
		maxTools  = fs.Float64("max-tool-calls", 0, "override: maximum mean tool calls per case")
		maxCostPC = fs.Float64("max-cost-per-case", 0, "override: maximum cost per case in USD")
	)
	if err := fs.Parse(args); err != nil {
		return exitCannotDo
	}
	fail := func(format string, a ...any) int {
		warn(stderr, "evals: "+format+"\n", a...)
		return exitCannotDo
	}

	all, err := evals.LoadCases()
	if err != nil {
		return fail("%v", err)
	}
	recFS := os.DirFS(*recordings)
	var recorded []string
	if *model == evals.ModeRecorded {
		if recorded, err = evals.RecordedCases(recFS); err != nil {
			return fail("reading recordings: %v", err)
		}
	}
	selected, err := evals.Selection{Mode: *model, IDs: evals.IDsFlag(*cases), Max: *maxCases, AllowLarge: *allowLarge, Recorded: recorded}.Select(all)
	if err != nil {
		return fail("%v", err)
	}
	if *record && *model != evals.ModeClaude {
		return fail("-record needs -model claude")
	}

	// Thresholds: the per-model entry of the file, then flag overrides.
	thr, err := loadThresholds(*thrFile)
	if err != nil {
		return fail("%v", err)
	}
	t, ok := thr[*model]
	if !ok {
		return fail("no thresholds for model %q", *model)
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "min-accuracy":
			t.MinAccuracy = *minAcc
		case "min-schema-first-try":
			t.MinSchemaValidFirstTry = *minFirst
		case "min-schema-after-retry":
			t.MinSchemaValidFinal = *minFinal
		case "max-invented-evidence":
			t.MaxInventedEvidenceRate = *maxInv
		case "max-tool-calls":
			t.MaxToolCallsPerCase = *maxTools
		case "max-cost-per-case":
			t.MaxCostPerCaseUSD = *maxCostPC
		}
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	runner := &evals.Runner{Progress: func(c evals.CaseResult) {
		status := "ok"
		switch {
		case c.Error != "":
			status = "ERROR"
		case !c.Correct:
			status = "wrong"
		}
		warn(stderr, "  %-52s %-5s verdict %-19s $%.4f\n", c.ID, status, c.Verdict, c.CostUSD)
	}}
	var secrets []string
	switch *model {
	case evals.ModeStub:
		runner.NewModel = func(evals.Case) (triage.Model, error) { return triage.StubModel{}, nil }
	case evals.ModeRecorded:
		recs := map[string]*evals.Recording{}
		var problems []string
		for _, c := range selected {
			rec, err := evals.LoadRecording(recFS, c.ID)
			if err == nil {
				err = rec.CheckCurrent()
			}
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			recs[c.ID] = rec
		}
		if len(problems) > 0 {
			warn(stderr, "evals: the recordings cannot be replayed:\n  %s\n\nRefresh them from a real run (see evals/README.md, \"Refreshing the recordings\").\n", strings.Join(problems, "\n  "))
			return exitCannotDo
		}
		runner.NewModel = func(c evals.Case) (triage.Model, error) { return evals.NewReplay(recs[c.ID]), nil }
		runner.Finish = func(c evals.Case, m triage.Model) error {
			if n := m.(*evals.Replay).Unused(); n > 0 {
				return fmt.Errorf("%w: case %s: %d recorded model calls were not asked for", evals.ErrDiverged, c.ID, n)
			}
			return nil
		}
	case evals.ModeClaude:
		key := getenv("ANTHROPIC_API_KEY")
		if strings.TrimSpace(key) == "" {
			return fail("-model claude needs ANTHROPIC_API_KEY in the environment")
		}
		secrets = append(secrets, key)
		cm, err := claude.New(claude.Options{APIKey: key, Model: *claudeName, Effort: *effort, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			return fail("%v", err)
		}
		runner.Spend = &evals.Spend{Limit: *budget}
		runner.MaxAttempts = *attempts
		runner.NewModel = func(evals.Case) (triage.Model, error) {
			if *record {
				return &evals.Recorder{Inner: cm}, nil
			}
			return cm, nil
		}
		if *record {
			runner.Finish = func(c evals.Case, m triage.Model) error {
				return evals.SaveRecording(*recordings, m.(*evals.Recorder).Recording(c.ID, time.Now()), secrets...)
			}
		}
		warn(stderr, "evals: %d live cases with %s (effort %s), spend budget $%.2f\n", len(selected), cm.Name(), *effort, *budget)
	default:
		return fail("unknown -model %q (stub, recorded or claude)", *model)
	}

	rep, err := runner.Run(ctx, *model, selected)
	if err != nil {
		return fail("%v", err)
	}
	rep.Thresholds = &t
	rep.Failures = rep.Metrics.Check(t)
	if rep.Aborted != "" {
		rep.Failures = append(rep.Failures, "the run stopped early: "+rep.Aborted)
	}
	evals.Print(stdout, rep)

	if *report != "none" {
		path := *report
		if path == "" {
			path = filepath.Join("evals", "results", fmt.Sprintf("%s-%s.json", *model, time.Now().UTC().Format("20060102T150405Z")))
		}
		if err := writeReport(path, rep, secrets); err != nil {
			return fail("%v", err)
		}
		warn(stdout, "\nreport: %s\n", path)
	}
	switch {
	case rep.Aborted != "", rep.Metrics.Diverged > 0:
		if rep.Metrics.Diverged > 0 {
			warn(stderr, "evals: the recordings no longer match the agent, the prompt or the fixtures. Refresh them (evals/README.md, \"Refreshing the recordings\").\n")
		}
		return exitCannotDo
	case len(rep.Failures) > 0:
		return exitMissed
	}
	return exitOK
}

func loadThresholds(path string) (map[string]evals.Thresholds, error) {
	if path == "" {
		return evals.LoadThresholds()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]evals.Thresholds
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func writeReport(path string, rep *evals.Report, secrets []string) error {
	b, err := json.MarshalIndent(rep, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := evals.ScanForSecrets(b, secrets...); err != nil {
		return errors.New("not writing the report: " + err.Error())
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// warn writes to w, ignoring a write error: there is nowhere to report it.
func warn(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
