// Package scoring consumes payment events, maintains velocity counters and
// opens fraud cases when a rule fires.
package scoring

import (
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
)

// CardTestingRule is the rule name recorded on cases opened by CardTesting.
const CardTestingRule = "card_testing"

// CardTesting flags an account that makes many small payments in a short
// window, the pattern fraudsters use to check stolen card numbers.
type CardTesting struct {
	// MinCount is how many small payments inside Window trigger the rule.
	MinCount int
	// MaxAmountMinor is the largest amount, in minor units, that counts as small.
	MaxAmountMinor int64
	// Window is how far back payments are counted.
	Window time.Duration
}

// CardTestingFromEnv reads the thresholds from CARDTEST_MIN_COUNT,
// CARDTEST_MAX_AMOUNT_MINOR and CARDTEST_WINDOW, with defaults of 5 payments of
// at most 5.00 within 10 minutes.
func CardTestingFromEnv() CardTesting {
	return CardTesting{
		MinCount:       config.Int("CARDTEST_MIN_COUNT", 5),
		MaxAmountMinor: int64(config.Int("CARDTEST_MAX_AMOUNT_MINOR", 500)),
		Window:         config.Duration("CARDTEST_WINDOW", 10*time.Minute),
	}
}

// IsSmall reports whether a payment of amountMinor counts towards the rule.
func (c CardTesting) IsSmall(amountMinor int64) bool {
	return amountMinor <= c.MaxAmountMinor
}

// Score returns the case score, from 0 to 100, for count small payments in the
// window, and whether the rule fires. Reaching MinCount scores 60 and every
// further payment adds 5, capped at 100.
func (c CardTesting) Score(count int) (score int, fires bool) {
	if count < c.MinCount {
		return 0, false
	}
	return min(100, 60+5*(count-c.MinCount)), true
}
