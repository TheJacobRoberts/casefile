package seed

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

// Accounts returns n synthetic account IDs, such as seed-acct-0007. They are
// stable across runs, so repeated runs keep spreading traffic over the same set.
func Accounts(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("seed-acct-%04d", i+1)
	}
	return ids
}

// Background describes steady, benign payment traffic.
type Background struct {
	Accounts []string
	// Rate is payments per second.
	Rate float64
	// Duration is how long to send for.
	Duration time.Duration
	// MinAmountMinor and MaxAmountMinor bound the amounts. Keep MinAmountMinor
	// above the card-testing amount ceiling so the traffic never looks like
	// card testing and opens no cases.
	MinAmountMinor, MaxAmountMinor int64
}

// Run sends payments at the configured rate until Duration passes or ctx ends,
// and returns how many were accepted. The first failure stops the run.
func (b Background) Run(ctx context.Context, c *Client) (int, error) {
	if len(b.Accounts) == 0 || b.Rate <= 0 || b.Duration <= 0 {
		return 0, fmt.Errorf("background traffic needs accounts, a positive rate and a positive duration")
	}
	if b.MinAmountMinor <= 0 || b.MaxAmountMinor < b.MinAmountMinor {
		return 0, fmt.Errorf("invalid amount range %d..%d", b.MinAmountMinor, b.MaxAmountMinor)
	}
	ctx, cancel := context.WithTimeout(ctx, b.Duration)
	defer cancel()
	tick := time.NewTicker(time.Duration(float64(time.Second) / b.Rate))
	defer tick.Stop()
	sent := 0
	for {
		select {
		case <-ctx.Done():
			return sent, nil
		case <-tick.C:
		}
		p := Payment{
			AccountID:   b.Accounts[rand.IntN(len(b.Accounts))],                              //nolint:gosec // synthetic data
			AmountMinor: b.MinAmountMinor + rand.Int64N(b.MaxAmountMinor-b.MinAmountMinor+1), //nolint:gosec // synthetic data
		}
		if err := c.Send(ctx, p); err != nil {
			if ctx.Err() != nil {
				return sent, nil
			}
			return sent, err
		}
		sent++
	}
}
