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

	"github.com/TheJacobRoberts/casefile/internal/scoring"
)

// Env is everything a scenario needs.
type Env struct {
	Client *Client
	// Rule holds the card-testing thresholds the scorer runs with.
	Rule scoring.CardTesting
	// BackofficeURL, when set, lets a scenario wait for and print the case it
	// expects. Empty means fire and forget.
	BackofficeURL string
	// WaitTimeout bounds how long a scenario waits for its case.
	WaitTimeout time.Duration
	Out         io.Writer
}

// Scenario replays one attack pattern through the ingest API.
type Scenario func(ctx context.Context, env Env) error

// scenarios is the registry of named scenarios. Add new ones with one entry
// here; the CLI and the tests look them up by name.
var scenarios = map[string]Scenario{
	"card-testing": CardTesting,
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
	r := env.Rule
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
	c, err := waitForCase(ctx, env, account, scoring.CardTestingRule)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Out, "card-testing: case %s is %s for %s with score %d\n", c.ID, c.Status, c.AccountID, c.Score)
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
	q := url.Values{"rule": {rule}, "status": {"open"}}
	for {
		cases, err := listCases(ctx, env.BackofficeURL, q)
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

func listCases(ctx context.Context, base string, q url.Values) ([]caseView, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/cases?"+q.Encode(), nil)
	if err != nil {
		return nil, err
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
