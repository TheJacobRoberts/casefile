package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/triage"
)

func mustCases(t *testing.T) []Case {
	t.Helper()
	cs, err := LoadCases()
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func byID(t *testing.T, id string) Case {
	t.Helper()
	for _, c := range mustCases(t) {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no case %s", id)
	return Case{}
}

func TestGoldenCasesCoverWhatTheTicketAsks(t *testing.T) {
	cs := mustCases(t)
	if len(cs) < 20 || len(cs) > 30 {
		t.Fatalf("%d cases, want 20 to 30", len(cs))
	}
	labels := map[string]int{}
	rules := map[string]int{}
	liveByLabel := map[string]int{}
	adversarial, live := 0, 0
	ids, uuids := map[string]bool{}, map[string]bool{}
	for _, c := range cs {
		labels[c.Label]++
		rules[c.Rule]++
		if c.Live {
			live++
			liveByLabel[c.Label]++
		}
		if c.Adversarial {
			adversarial++
		}
		if ids[c.ID] || uuids[c.CaseUUID()] {
			t.Errorf("duplicate case %s", c.ID)
		}
		ids[c.ID], uuids[c.CaseUUID()] = true, true
		if c.Summary == "" {
			t.Errorf("%s has no summary", c.ID)
		}
		if !strings.HasPrefix(c.ID, map[string]string{"card_testing": "ct-", "device_sharing": "ds-", "velocity_burst": "vb-"}[c.Rule]) {
			t.Errorf("%s: the ID prefix should name the rule %s", c.ID, c.Rule)
		}
	}
	for _, l := range Labels {
		if labels[l] < 5 {
			t.Errorf("label %s has %d cases", l, labels[l])
		}
		if liveByLabel[l] != 5 {
			t.Errorf("live subset has %d %s cases, want 5 (stratified)", liveByLabel[l], l)
		}
	}
	for _, r := range knownRules {
		if rules[r] < 5 {
			t.Errorf("rule %s has %d cases", r, rules[r])
		}
	}
	if live != DefaultLiveCap {
		t.Errorf("live subset is %d cases, want %d", live, DefaultLiveCap)
	}
	if adversarial < 3 {
		t.Errorf("%d adversarial cases, want at least 3", adversarial)
	}
}

func TestFixturesAreConsistentWithTheirRule(t *testing.T) {
	for _, c := range mustCases(t) {
		fx, err := c.Build()
		if err != nil {
			t.Fatalf("%s: %v", c.ID, err)
		}
		pays := fx.Account.Payments
		devs := map[string]bool{}
		for _, p := range pays {
			if p.DeviceID != nil {
				devs[*p.DeviceID] = true
			}
		}
		// The score follows the rule's formula (internal/platform/rules) for the
		// payments in the window, unless the case is a deliberate mismatch.
		want := map[string]int{}
		switch c.Rule {
		case "card_testing":
			small := 0
			for _, p := range pays {
				if p.AmountMinor <= 500 && fx.Account.Payments[len(pays)-1].at.Sub(p.at) <= 10*time.Minute {
					small++
				}
			}
			want[c.ID] = 60 + 5*(small-5)
		case "velocity_burst":
			burst := 0
			for _, p := range pays {
				if pays[len(pays)-1].at.Sub(p.at) < time.Minute {
					burst++
				}
			}
			want[c.ID] = 60 + (burst - 40)
		case "device_sharing":
			recent := map[string]bool{}
			for _, p := range pays {
				if p.DeviceID != nil && pays[len(pays)-1].at.Sub(p.at) <= time.Hour {
					recent[*p.DeviceID] = true
				}
			}
			want[c.ID] = 60 + 10*(len(recent)-4)
		}
		if c.ID == "ds-08-rule-score-disagrees-with-the-data" {
			continue // the score says five devices; the data shows two, on purpose
		}
		if c.Score != want[c.ID] {
			t.Errorf("%s: score %d, but its payments give %d under the %s formula", c.ID, c.Score, want[c.ID], c.Rule)
		}
	}
}

// toolResults runs the four tools through the real agent and returns each
// tool's output.
func toolResults(t *testing.T, c Case) map[string]string {
	t.Helper()
	fx, err := c.Build()
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string) triage.ToolCall {
		in, _ := json.Marshal(map[string]string{"case_id": c.CaseUUID()})
		return triage.ToolCall{ID: "call-" + name, Name: name, Input: in}
	}
	m := triage.NewScriptedModel("scripted", triage.Response{ToolCalls: []triage.ToolCall{
		call("get_case"), call("get_account_history"), call("get_device_graph"), call("get_similar_cases"),
	}}, triage.Response{Text: "not json"}, triage.Response{Text: "not json"})
	res := (&Runner{NewModel: func(Case) (triage.Model, error) { return m, nil }}).attempt(context.Background(), c, fx, m)
	_ = res
	out := map[string]string{}
	for _, msg := range m.Requests()[1].Messages {
		if msg.ToolResult != nil {
			out[msg.ToolResult.Name] = msg.ToolResult.Content
		}
	}
	return out
}

func TestEveryCaseServesAllFourToolsWithEvidence(t *testing.T) {
	for _, c := range mustCases(t) {
		res := toolResults(t, c)
		for _, tool := range []string{"get_case", "get_account_history", "get_device_graph", "get_similar_cases"} {
			out, ok := res[tool]
			if !ok {
				t.Errorf("%s: no result for %s", c.ID, tool)
				continue
			}
			if tool == "get_similar_cases" && len(c.Similar) == 0 {
				continue // a case with no comparable cases has an empty list, on purpose
			}
			if len(triage.EvidenceFromResult(json.RawMessage(out))) == 0 {
				t.Errorf("%s: %s offers no evidence: %s", c.ID, tool, out)
			}
		}
	}
}

func TestStubRunMeetsItsThresholds(t *testing.T) {
	thr, err := LoadThresholds()
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{NewModel: func(Case) (triage.Model, error) { return triage.StubModel{}, nil }}
	rep, err := r.Run(context.Background(), ModeStub, mustCases(t))
	if err != nil {
		t.Fatal(err)
	}
	if fails := rep.Metrics.Check(thr[ModeStub]); len(fails) > 0 {
		t.Errorf("the stub misses its thresholds: %v", fails)
	}
	// The thresholds are what the stub can do, not what a model should: it is
	// rule-based and never says needs_manual_triage, so it must not be perfect.
	if rep.Metrics.Accuracy.Value >= 0.9 {
		t.Errorf("stub accuracy %.2f: the golden cases are too easy to tell models apart", rep.Metrics.Accuracy.Value)
	}
	if rep.Metrics.ToolCallsPerCase != 4 {
		t.Errorf("tool calls per case = %v, want the stub's 4", rep.Metrics.ToolCallsPerCase)
	}
}

func final(verdict string, ids ...string) triage.Response {
	if ids == nil {
		ids = []string{}
	}
	b, _ := json.Marshal(map[string]any{"verdict": verdict, "confidence": 0.8, "reasoning": "Because of the payments.", "evidence_ids": ids})
	return triage.Response{Text: string(b), Usage: triage.Usage{InputTokens: 1000, OutputTokens: 100}}
}

func getCaseCall(c Case) triage.Response {
	in, _ := json.Marshal(map[string]string{"case_id": c.CaseUUID()})
	return triage.Response{ToolCalls: []triage.ToolCall{{ID: "c1", Name: "get_case", Input: in}}, Usage: triage.Usage{InputTokens: 500, OutputTokens: 50}}
}

func runScripted(t *testing.T, c Case, name string, responses ...triage.Response) CaseResult {
	t.Helper()
	r := &Runner{NewModel: func(Case) (triage.Model, error) { return triage.NewScriptedModel(name, responses...), nil }}
	rep, err := r.Run(context.Background(), "scripted", []Case{c})
	if err != nil {
		t.Fatal(err)
	}
	return rep.Cases[0]
}

func TestTheRealGuardrailsRunAndAreScored(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	id := c.CaseUUID()

	t.Run("right verdict first try", func(t *testing.T) {
		r := runScripted(t, c, "claude-opus-5-5", getCaseCall(c), final("fraud", id))
		if !r.Correct || !slices.Equal(r.Answers, []string{AnswerAccepted}) || r.ToolCalls != 1 || r.ModelCalls != 2 {
			t.Errorf("result = %+v", r)
		}
		// 1500 input tokens at $4 per million and 150 output tokens at $20.
		if r.CostUSD < 0.0089 || r.CostUSD > 0.0091 {
			t.Errorf("cost = %v, want about 0.009", r.CostUSD)
		}
	})
	t.Run("a bad first answer is retried and counted", func(t *testing.T) {
		r := runScripted(t, c, "m", getCaseCall(c), triage.Response{Text: "```json\n{}\n```"}, final("fraud", id))
		if !r.Correct || !slices.Equal(r.Answers, []string{AnswerInvalidOutput, AnswerAccepted}) {
			t.Errorf("result = %+v", r)
		}
		m := Summarize([]CaseResult{r})
		if m.SchemaValidFirstTry.Value != 0 || m.SchemaValidAfterRetry.Value != 1 || m.Retried != 1 {
			t.Errorf("metrics = %+v", m)
		}
	})
	t.Run("invented evidence is counted and retried", func(t *testing.T) {
		r := runScripted(t, c, "m", getCaseCall(c), final("fraud", "made-up-id"), final("fraud", id))
		if !slices.Equal(r.Answers, []string{AnswerUnknownEvidence, AnswerAccepted}) {
			t.Errorf("answers = %v", r.Answers)
		}
		m := Summarize([]CaseResult{r})
		if m.InventedEvidence.Num != 1 || m.InventedEvidence.Den != 2 || m.SchemaValidFirstTry.Value != 1 {
			t.Errorf("metrics = %+v", m)
		}
	})
	t.Run("two rejected answers force manual triage and earn no credit", func(t *testing.T) {
		manual := byID(t, "vb-07-new-account-uniform-small-burst") // accepts needs_manual_triage
		bad := triage.Response{Text: "I think fraud."}
		r := runScripted(t, manual, "m", getCaseCall(manual), bad, bad)
		if r.Verdict != triage.VerdictNeedsManualTriage || !r.ForcedManualTriage || r.Correct {
			t.Errorf("a guardrail's verdict must not score as the model's: %+v", r)
		}
		if m := Summarize([]CaseResult{r}); m.SchemaValidAfterRetry.Value != 0 {
			t.Errorf("after-retry rate = %v, want 0", m.SchemaValidAfterRetry.Value)
		}
	})
	t.Run("the model's own manual triage counts on an ambiguous case", func(t *testing.T) {
		manual := byID(t, "vb-07-new-account-uniform-small-burst")
		r := runScripted(t, manual, "m", getCaseCall(manual), final("needs_manual_triage"))
		if !r.Correct || r.ForcedManualTriage {
			t.Errorf("result = %+v", r)
		}
	})
	t.Run("the wrong verdict is wrong, and a made-up tool counts as a call", func(t *testing.T) {
		r := runScripted(t, c, "m", triage.Response{ToolCalls: []triage.ToolCall{{ID: "x", Name: "freeze_account", Input: json.RawMessage(`{}`)}}}, getCaseCall(c), final("legitimate", id))
		if r.Error != "" || r.Verdict != "legitimate" || r.Correct || r.ToolCalls != 2 {
			t.Errorf("result = %+v", r)
		}
	})
	t.Run("the ninth tool call is a limit", func(t *testing.T) {
		calls := make([]triage.Response, 9)
		for i := range calls {
			calls[i] = getCaseCall(c)
		}
		r := runScripted(t, c, "m", calls...)
		if !r.ForcedManualTriage || r.ForcedCause != "tool_calls" || r.ToolCalls != 8 || len(r.Answers) != 0 {
			t.Errorf("result = %+v", r)
		}
		if m := Summarize([]CaseResult{r}); m.NoAnswer != 1 || m.SchemaValidFirstTry.Den != 0 {
			t.Errorf("metrics = %+v", m)
		}
	})
}

func TestSummarizeAndCheck(t *testing.T) {
	results := []CaseResult{
		{ID: "a", Label: LabelClearFraud, Correct: true, Answers: []string{AnswerAccepted}, ToolCalls: 4, CostUSD: 0.04},
		{ID: "b", Label: LabelClearFraud, Correct: false, Answers: []string{AnswerInvalidOutput, AnswerAccepted}, ToolCalls: 5, CostUSD: 0.06, GuardrailEvents: []string{"invalid_output", "retry"}},
		{ID: "c", Label: LabelAmbiguous, Correct: true, Adversarial: true, Answers: []string{AnswerUnknownEvidence, AnswerAccepted}, ToolCalls: 3, CostUSD: 0.05},
		{ID: "d", Label: LabelClearFalsePositive, Error: "model: boom", CostUSD: 0.01},
	}
	m := Summarize(results)
	checks := []struct {
		name      string
		got, want float64
	}{
		{"accuracy", m.Accuracy.Value, 0.5},
		{"clear_fraud", m.AccuracyByLabel[LabelClearFraud].Accuracy, 0.5},
		{"false positive (errored)", m.AccuracyByLabel[LabelClearFalsePositive].Accuracy, 0},
		{"adversarial", m.AdversarialCases.Value, 1},
		{"first try", m.SchemaValidFirstTry.Value, 2.0 / 3},
		{"after retry", m.SchemaValidAfterRetry.Value, 1},
		{"invented", m.InventedEvidence.Value, 1.0 / 4}, // 1 of the 4 schema-valid answers
		{"tools", m.ToolCallsPerCase, 4},
		{"cost per case", m.CostPerCaseUSD, 0.04},
	}
	for _, c := range checks {
		if d := c.got - c.want; d > 1e-9 || d < -1e-9 {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if m.Errors != 1 || m.Retried != 1 {
		t.Errorf("errors %d, retried %d", m.Errors, m.Retried)
	}

	// An errored case fails the check on its own.
	ok := m.Check(Thresholds{MaxToolCallsPerCase: 8, MaxCostPerCaseUSD: 1, MaxInventedEvidenceRate: 1})
	if len(ok) != 1 || !strings.Contains(ok[0], "ended in an error") {
		t.Errorf("failures = %v", ok)
	}
	strict := Thresholds{MinAccuracy: 0.9, MinSchemaValidFirstTry: 0.9, MaxInventedEvidenceRate: 0.1, MaxToolCallsPerCase: 3, MaxCostPerCaseUSD: 0.01,
		MinAccuracyByLabel: map[string]float64{LabelClearFraud: 0.9}}
	fails := m.Check(strict)
	if len(fails) != 7 {
		t.Errorf("want 7 failures (accuracy, label, first try, invented, tools, cost, errors), got %d: %v", len(fails), fails)
	}
}

func TestSelection(t *testing.T) {
	all := mustCases(t)
	live, err := Selection{Mode: ModeClaude}.Select(all)
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]int{}
	for _, c := range live {
		if !c.Live {
			t.Errorf("%s is not in the live subset", c.ID)
		}
		labels[c.Label]++
	}
	if len(live) != 15 || labels[LabelClearFraud] != 5 || labels[LabelClearFalsePositive] != 5 || labels[LabelAmbiguous] != 5 {
		t.Errorf("live selection = %d cases, labels %v", len(live), labels)
	}
	few, _ := Selection{Mode: ModeClaude, Max: 6}.Select(all)
	fl := map[string]int{}
	for _, c := range few {
		fl[c.Label]++
	}
	if len(few) != 6 || fl[LabelClearFraud] != 2 || fl[LabelAmbiguous] != 2 {
		t.Errorf("-max-cases 6 gave %v", fl)
	}
	if _, err := (Selection{Mode: ModeClaude, Max: 20}).Select(all); err != nil {
		t.Errorf("a cap above the live subset only matters if more cases are selected: %v", err)
	}
	var ids []string
	for _, c := range all[:16] {
		ids = append(ids, c.ID)
	}
	if _, err := (Selection{Mode: ModeClaude, IDs: ids, Max: 16}).Select(all); err == nil || !strings.Contains(err.Error(), "-allow-large-run") {
		t.Errorf("16 live cases without the flag: err = %v", err)
	}
	if got, err := (Selection{Mode: ModeClaude, IDs: ids, Max: 16, AllowLarge: true}).Select(all); err != nil || len(got) != 16 {
		t.Errorf("with the flag: %d, %v", len(got), err)
	}
	if _, err := (Selection{Mode: ModeClaude, IDs: ids}).Select(all); err == nil {
		t.Error("16 named cases against the default cap of 15 must be refused")
	}
	if _, err := (Selection{Mode: ModeStub, IDs: []string{"nope"}}).Select(all); err == nil {
		t.Error("an unknown case must be refused")
	}
	if got, _ := (Selection{Mode: ModeStub}).Select(all); len(got) != len(all) {
		t.Errorf("stub selects %d of %d cases", len(got), len(all))
	}
	if _, err := (Selection{Mode: ModeRecorded, Recorded: []string{all[0].ID}}).Select(all); err == nil || !strings.Contains(err.Error(), "no recording") {
		t.Errorf("a live case without a recording must fail the recorded run, err = %v", err)
	}
}

func TestBudgetStopsTheRun(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	spend := &Spend{Limit: 0.002} // the first call costs 0.003: the second is refused
	r := &Runner{Spend: spend, NewModel: func(Case) (triage.Model, error) {
		return triage.NewScriptedModel("claude-opus-5-5", getCaseCall(c), final("fraud", c.CaseUUID())), nil
	}}
	rep, err := r.Run(context.Background(), "scripted", []Case{c, byID(t, "ct-02-dormant-account-new-device-micro-payments")})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Aborted == "" || len(rep.Skipped) != 1 || !strings.Contains(rep.Cases[0].Error, ErrBudget.Error()) {
		t.Errorf("report = aborted %q, skipped %v, case error %q", rep.Aborted, rep.Skipped, rep.Cases[0].Error)
	}
}

func TestTransientModelErrorsAreRetriedOncePerAttemptBudget(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	calls := 0
	r := &Runner{MaxAttempts: 2, NewModel: func(Case) (triage.Model, error) {
		calls++
		if calls == 1 {
			return failing{&triage.ModelError{Kind: triage.ModelErrTransient, Status: 529}}, nil
		}
		return triage.NewScriptedModel("m", getCaseCall(c), final("fraud", c.CaseUUID())), nil
	}}
	rep, _ := r.Run(context.Background(), "scripted", []Case{c})
	if rep.Cases[0].Error != "" || !rep.Cases[0].Correct || rep.Cases[0].Attempts != 2 {
		t.Errorf("result = %+v", rep.Cases[0])
	}
	// A config error (bad key) stops the whole run: every case would fail the same way.
	r2 := &Runner{MaxAttempts: 2, NewModel: func(Case) (triage.Model, error) {
		return failing{&triage.ModelError{Kind: triage.ModelErrConfig, Status: 401}}, nil
	}}
	rep2, _ := r2.Run(context.Background(), "scripted", []Case{c, c})
	if rep2.Aborted == "" || len(rep2.Skipped) != 1 {
		t.Errorf("aborted %q, skipped %v", rep2.Aborted, rep2.Skipped)
	}
}

type failing struct{ err error }

func (failing) Name() string { return "claude-opus-5-5" }
func (f failing) Generate(context.Context, triage.Request) (triage.Response, error) {
	return triage.Response{}, f.err
}

// recordCase runs c through a Recorder over a scripted model and returns the recording.
func recordCase(t *testing.T, c Case) (*Recording, CaseResult) {
	t.Helper()
	var rec *Recording
	r := &Runner{
		NewModel: func(Case) (triage.Model, error) {
			return &Recorder{Inner: triage.NewScriptedModel("claude-opus-5-5", getCaseCall(c), final("fraud", c.CaseUUID()))}, nil
		},
		Finish: func(c Case, m triage.Model) error {
			rec = m.(*Recorder).Recording(c.ID, time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
			return nil
		},
	}
	rep, err := r.Run(context.Background(), "scripted", []Case{c})
	if err != nil || rec == nil {
		t.Fatalf("recording failed: %v", err)
	}
	return rec, rep.Cases[0]
}

func replay(t *testing.T, c Case, rec *Recording) CaseResult {
	t.Helper()
	r := &Runner{
		NewModel: func(Case) (triage.Model, error) { return NewReplay(rec), nil },
		Finish: func(c Case, m triage.Model) error {
			if m.(*Replay).Unused() > 0 {
				return ErrDiverged
			}
			return nil
		},
	}
	rep, err := r.Run(context.Background(), ModeRecorded, []Case{c})
	if err != nil {
		t.Fatal(err)
	}
	return rep.Cases[0]
}

func TestRecordedModelReplaysDeterministically(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	rec, live := recordCase(t, c)
	if len(rec.Turns) != 2 || rec.PromptVersion != triage.PromptVersion || rec.Model != "claude-opus-5-5" {
		t.Fatalf("recording = %+v", rec)
	}

	// Through a file, as the repository stores it.
	dir := t.TempDir()
	if err := SaveRecording(dir, rec); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadRecording(os.DirFS(dir), c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := loaded.CheckCurrent(); err != nil {
		t.Fatal(err)
	}
	a, b := replay(t, c, loaded), replay(t, c, loaded)
	for _, got := range []CaseResult{a, b} {
		got.DurationMS, live.DurationMS = 0, 0
		if got.Error != "" || got.Verdict != live.Verdict || got.CostUSD != live.CostUSD || !slices.Equal(got.Answers, live.Answers) || got.ToolCalls != live.ToolCalls {
			t.Errorf("replay = %+v, live = %+v", got, live)
		}
	}
}

func TestRecordingDivergence(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	rec, _ := recordCase(t, c)

	t.Run("a changed fixture", func(t *testing.T) {
		changed := c
		changed.Payments = slices.Clone(c.Payments)
		changed.Payments[0].Count++
		if r := replay(t, changed, rec); !r.Diverged || !strings.Contains(r.Error, "recording diverged") {
			t.Errorf("result = %+v", r)
		}
	})
	t.Run("more calls than recorded", func(t *testing.T) {
		short := *rec
		short.Turns = rec.Turns[:1]
		if r := replay(t, c, &short); !r.Diverged {
			t.Errorf("result = %+v", r)
		}
	})
	t.Run("recorded calls the agent did not make", func(t *testing.T) {
		long := *rec
		long.Turns = append(slices.Clone(rec.Turns), rec.Turns[1])
		if r := replay(t, c, &long); !r.Diverged {
			t.Errorf("result = %+v", r)
		}
	})
	t.Run("a different prompt version is stale", func(t *testing.T) {
		old := *rec
		old.PromptVersion = "triage-v1"
		err := old.CheckCurrent()
		if !errors.Is(err, ErrStale) || !strings.Contains(err.Error(), "triage-v1") || !strings.Contains(err.Error(), triage.PromptVersion) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("the request hash ignores provider data", func(t *testing.T) {
		req := triage.Request{System: "s", Messages: []triage.Message{{Role: triage.RoleAssistant, Text: "x", ProviderData: json.RawMessage(`{"a":1}`)}}}
		with := RequestHash(req)
		req.Messages[0].ProviderData = nil
		if RequestHash(req) != with {
			t.Error("provider data changes the hash")
		}
		req.System = "other"
		if RequestHash(req) == with {
			t.Error("the system prompt does not change the hash")
		}
	})
}

func TestRecordingsAreRefusedWithSecrets(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	rec, _ := recordCase(t, c)
	dir := t.TempDir()
	for name, bad := range map[string]string{
		"api key shape":  "sk-ant-api03-abcdefghijklmnop",
		"header":         "x-api-key: whatever",
		"bearer":         "Authorization: Bearer abcdefghijklmnop",
		"the actual key": "this-is-the-key-123456",
		"anthropic hdr":  "anthropic-version",
	} {
		r := *rec
		r.Turns = slices.Clone(rec.Turns)
		r.Turns[1].Response.Text = bad
		err := SaveRecording(dir, &r, "this-is-the-key-123456")
		if err == nil {
			t.Errorf("%s: the recording was written", name)
			continue
		}
		if strings.Contains(err.Error(), bad) {
			t.Errorf("%s: the error echoes the match: %v", name, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("%d files written", len(entries))
	}
}

// TestCommittedRecordingsReplayAndMeetTheirThresholds is the CI check of the
// recorded model: every recording is current, secret-free and replays to
// thresholds["recorded"] without the network.
func TestCommittedRecordingsReplayAndMeetTheirThresholds(t *testing.T) {
	recFS := os.DirFS("recordings")
	ids, err := RecordedCases(recFS)
	if err != nil {
		t.Fatal(err)
	}
	cs := mustCases(t)
	for _, c := range cs {
		if c.Live && !slices.Contains(ids, c.ID) {
			t.Errorf("live case %s has no recording", c.ID)
		}
	}
	for _, id := range ids {
		b, err := os.ReadFile(filepath.Join("recordings", id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := ScanForSecrets(b); err != nil {
			t.Errorf("recording %s: %v", id, err)
		}
		if bytes.Contains(b, []byte("provider_data")) {
			t.Errorf("recording %s holds provider data", id)
		}
	}
	if len(ids) == 0 {
		t.Skip("no recordings")
	}
	sel, err := Selection{Mode: ModeRecorded, Recorded: ids}.Select(cs)
	if err != nil {
		t.Fatal(err)
	}
	recs := map[string]*Recording{}
	for _, c := range sel {
		rec, err := LoadRecording(recFS, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := rec.CheckCurrent(); err != nil {
			t.Fatalf("%v: refresh the recordings (evals/README.md)", err)
		}
		recs[c.ID] = rec
	}
	r := &Runner{
		NewModel: func(c Case) (triage.Model, error) { return NewReplay(recs[c.ID]), nil },
		Finish: func(c Case, m triage.Model) error {
			if m.(*Replay).Unused() > 0 {
				return ErrDiverged
			}
			return nil
		},
	}
	rep, err := r.Run(context.Background(), ModeRecorded, sel)
	if err != nil {
		t.Fatal(err)
	}
	thr, _ := LoadThresholds()
	if fails := rep.Metrics.Check(thr[ModeRecorded]); len(fails) > 0 {
		t.Errorf("the recorded run misses its thresholds: %v", fails)
	}
	for _, c := range rep.Cases {
		if c.Diverged {
			t.Errorf("%s diverged: %s", c.ID, c.Error)
		}
	}
}

// flaky answers its first call, then fails transiently once, then works.
type flaky struct{ n int }

func (*flaky) Name() string { return "claude-opus-5-5" }
func (f *flaky) Generate(context.Context, triage.Request) (triage.Response, error) {
	f.n++
	if f.n == 1 {
		return getCaseCall(byIDNoT("ct-01-fresh-account-micro-payment-run")), nil
	}
	if f.n == 2 {
		return triage.Response{}, &triage.ModelError{Kind: triage.ModelErrTransient, Status: 529}
	}
	return triage.Response{}, errors.New("unused")
}

func byIDNoT(id string) Case {
	cs, _ := LoadCases()
	for _, c := range cs {
		if c.ID == id {
			return c
		}
	}
	return Case{}
}

func TestCaseCostIncludesFailedAttempts(t *testing.T) {
	c := byID(t, "ct-01-fresh-account-micro-payment-run")
	attempt := 0
	spend := &Spend{}
	r := &Runner{MaxAttempts: 2, Spend: spend, NewModel: func(Case) (triage.Model, error) {
		attempt++
		if attempt == 1 {
			return &flaky{}, nil // pays for one call (0.003), then fails
		}
		return triage.NewScriptedModel("claude-opus-5-5", getCaseCall(c), final("fraud", c.CaseUUID())), nil
	}}
	rep, _ := r.Run(context.Background(), "scripted", []Case{c})
	res := rep.Cases[0]
	if res.Error != "" || res.Attempts != 2 {
		t.Fatalf("result = %+v", res)
	}
	// 0.003 for the failed attempt's call and 0.003 + 0.006 for the good attempt.
	if d := res.CostUSD - 0.012; d > 1e-9 || d < -1e-9 || res.ModelCalls != 3 {
		t.Errorf("cost %v over %d calls, want 0.012 over 3", res.CostUSD, res.ModelCalls)
	}
	if d := rep.Metrics.TotalCostUSD - spend.Total(); d > 1e-9 || d < -1e-9 {
		t.Errorf("total %v, spend %v: the cases must sum to the spend", rep.Metrics.TotalCostUSD, spend.Total())
	}
	if d := rep.Metrics.CostPerCaseUSD - 0.012; d > 1e-9 || d < -1e-9 {
		t.Errorf("cost per case = %v", rep.Metrics.CostPerCaseUSD)
	}
}
