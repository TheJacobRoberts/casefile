package seed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
)

// Env is everything a scenario needs.
type Env struct {
	Client *Client
	// Rules holds the thresholds the scorer runs with; scenarios size their
	// traffic from them, so they must match the scorer's.
	Rules rules.Set
	// BackofficeURL, when set, lets a scenario wait for and print the case it
	// expects. Empty means fire and forget.
	BackofficeURL string
	// BackofficeToken is the bearer token sent to the backoffice; its user needs
	// only read access. Empty sends no credentials, which the backoffice rejects.
	BackofficeToken string
	// WaitTimeout bounds how long a scenario waits for its case.
	WaitTimeout time.Duration
	Out         io.Writer
}

// Scenario replays one attack pattern through the ingest API.
type Scenario func(ctx context.Context, env Env) error

// scenarios is the registry of named scenarios. Add new ones with one entry
// here; the CLI and the tests look them up by name.
var scenarios = map[string]Scenario{
	"card-testing":       CardTesting,
	"shared-device-ring": SharedDeviceRing,
	"velocity-burst":     VelocityBurst,
}

// Names returns the registered scenario names, sorted.
func Names() []string {
	names := make([]string, 0, len(scenarios))
	for n := range scenarios {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Lookup returns the scenario registered under name.
func Lookup(name string) (Scenario, bool) {
	s, ok := scenarios[name]
	return s, ok
}

// CardTesting sends enough small payments from one fresh account to reach the
// rule's count threshold inside its window, then (given a backoffice URL) waits
// for the resulting card_testing case. The account ID is unique per run, so a
// repeat run opens a new case instead of being absorbed by an open one.
func CardTesting(ctx context.Context, env Env) error {
	r := env.Rules.CardTesting
	if r.MinCount <= 0 || r.MaxAmountMinor <= 0 || r.Window <= 0 {
		return fmt.Errorf("card-testing thresholds must be positive, got %+v", r)
	}
	account := "seed-cardtest-" + env.Client.RunID
	amount := min(r.MaxAmountMinor, 100) // small enough to count, however low the ceiling
	_, _ = fmt.Fprintf(env.Out, "card-testing: sending %d payments of %d minor units from %s\n", r.MinCount, amount, account)
	start := time.Now()
	for range r.MinCount {
		if err := env.Client.Send(ctx, Payment{AccountID: account, AmountMinor: amount}); err != nil {
			return err
		}
	}
	if elapsed := time.Since(start); elapsed >= r.Window {
		return fmt.Errorf("sending took %s, longer than the %s window, so the threshold was not crossed inside it", elapsed, r.Window)
	}
	if env.BackofficeURL == "" {
		return nil
	}
	c, err := waitForCase(ctx, env, account, rules.CardTestingName)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "card-testing: case %s is %s for %s with score %d\n", c.ID, c.Status, c.AccountID, c.Score)
	return nil
}

// bigAmount is a payment amount above the card-testing ceiling, so scenarios
// aimed at other rules do not also look like card testing.
func bigAmount(env Env) int64 { return max(1000, env.Rules.CardTesting.MaxAmountMinor+1) }

// RingLinkedAccounts is how many other accounts the shared-device-ring scenario
// has pay from the ring's devices.
const RingLinkedAccounts = 2

// SharedDeviceRing uses one fresh account from one more distinct device than the
// device-sharing rule allows inside its window, then waits for the
// device_sharing case. Amounts are large so only that rule fires. Two other
// accounts each make one payment from one of the ring's devices, so the case's
// account context shows linked accounts. They stay far below every rule's
// threshold and open no case.
func SharedDeviceRing(ctx context.Context, env Env) error {
	r := env.Rules.DeviceSharing
	if !r.Enabled() {
		return fmt.Errorf("device-sharing thresholds must be positive, got %+v", r)
	}
	account := "seed-devring-" + env.Client.RunID
	n := r.MaxDevices + 1
	_, _ = fmt.Fprintf(env.Out, "shared-device-ring: using %s from %d distinct devices\n", account, n)
	start := time.Now()
	for i := range n {
		p := Payment{AccountID: account, AmountMinor: bigAmount(env), DeviceID: fmt.Sprintf("seed-ring-%s-%d", env.Client.RunID, i+1)}
		if err := env.Client.Send(ctx, p); err != nil {
			return err
		}
	}
	if elapsed := time.Since(start); elapsed >= r.Window {
		return fmt.Errorf("sending took %s, longer than the %s window, so the threshold was not crossed inside it", elapsed, r.Window)
	}
	for i := range min(RingLinkedAccounts, n) {
		p := Payment{
			AccountID:   fmt.Sprintf("%s-linked-%d", account, i+1),
			AmountMinor: bigAmount(env),
			DeviceID:    fmt.Sprintf("seed-ring-%s-%d", env.Client.RunID, i+1),
		}
		if err := env.Client.Send(ctx, p); err != nil {
			return err
		}
	}
	return confirmCase(ctx, env, "shared-device-ring", account, rules.DeviceSharingName)
}

// VelocityBurst sends a fresh account's first payments in a rush: the rule's
// minimum count inside its short window. A fresh account has no earlier
// history, so its normal rate is zero and the count floor is what it crosses.
// Payments are large and from one stable device, so only the velocity-burst
// rule fires.
func VelocityBurst(ctx context.Context, env Env) error {
	r := env.Rules.VelocityBurst
	if !r.Enabled() {
		return fmt.Errorf("velocity-burst thresholds must be valid, got %+v", r)
	}
	account := "seed-burst-" + env.Client.RunID
	_, _ = fmt.Fprintf(env.Out, "velocity-burst: sending %d payments from %s\n", r.MinCount, account)
	start := time.Now()
	for range r.MinCount {
		if err := env.Client.Send(ctx, Payment{AccountID: account, AmountMinor: bigAmount(env), DeviceID: DeviceFor(account)}); err != nil {
			return err
		}
	}
	if elapsed := time.Since(start); elapsed >= r.ShortWindow {
		return fmt.Errorf("sending took %s, longer than the %s short window, so the burst was not fast enough", elapsed, r.ShortWindow)
	}
	return confirmCase(ctx, env, "velocity-burst", account, rules.VelocityBurstName)
}

// confirmCase waits for the scenario's case, when a backoffice URL is set, and
// prints it.
func confirmCase(ctx context.Context, env Env, scenario, account, rule string) error {
	if env.BackofficeURL == "" {
		return nil
	}
	c, err := waitForCase(ctx, env, account, rule)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "%s: case %s (%s) is %s for %s with score %d\n", scenario, c.ID, c.Rule, c.Status, c.AccountID, c.Score)
	return nil
}

type caseView struct {
	ID        string `json:"id"`
	AccountID string `json:"account_id"`
	Rule      string `json:"rule"`
	Score     int    `json:"score"`
	Status    string `json:"status"`
}

// waitForCase polls the backoffice API until an open case for account and rule
// exists.
func waitForCase(ctx context.Context, env Env, account, rule string) (caseView, error) {
	timeout := env.WaitTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// limit=500 is the API maximum: with the default page of 100, the new case
	// could sort past the end once many cases are open.
	q := url.Values{"rule": {rule}, "status": {"open"}, "limit": {"500"}}
	for {
		cases, err := listCases(ctx, env.BackofficeURL, env.BackofficeToken, q)
		if err == nil {
			for _, c := range cases {
				if c.AccountID == account {
					return c, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return caseView{}, fmt.Errorf("no %s case for %s in the backoffice within %s (is the scorer running?)", rule, account, timeout)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func listCases(ctx context.Context, base, token string, q url.Values) ([]caseView, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/cases?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // URL is operator-supplied
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("backoffice returned %d", resp.StatusCode)
	}
	var body struct {
		Cases []caseView `json:"cases"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	return body.Cases, nil
}
