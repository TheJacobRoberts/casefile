// Package rules is the single place where the fraud rules and their thresholds
// are defined. Each rule has a name (recorded on the cases it opens), env-based
// configuration with defaults, and a pure scoring function of the facts it
// needs. The scorer evaluates them and the seed tool reads the same thresholds
// to build matching scenarios, so neither imports the other's internals.
package rules

import (
	"time"

	"github.com/TheJacobRoberts/casefile/internal/platform/config"
)

// Rule names, as recorded on cases.
const (
	CardTestingName   = "card_testing"
	DeviceSharingName = "device_sharing"
	VelocityBurstName = "velocity_burst"
)

// Names lists every rule name.
var Names = []string{CardTestingName, DeviceSharingName, VelocityBurstName}

// Set holds every rule with its thresholds.
type Set struct {
	CardTesting   CardTesting
	DeviceSharing DeviceSharing
	VelocityBurst VelocityBurst
}

// FromEnv reads every rule's thresholds from the environment (see each rule).
func FromEnv() Set {
	return Set{CardTesting: CardTestingFromEnv(), DeviceSharing: DeviceSharingFromEnv(), VelocityBurst: VelocityBurstFromEnv()}
}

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

// CardTestingFromEnv reads CARDTEST_MIN_COUNT (5), CARDTEST_MAX_AMOUNT_MINOR
// (500, i.e. 5.00) and CARDTEST_WINDOW (10m).
func CardTestingFromEnv() CardTesting {
	return CardTesting{
		MinCount:       config.Int("CARDTEST_MIN_COUNT", 5),
		MaxAmountMinor: int64(config.Int("CARDTEST_MAX_AMOUNT_MINOR", 500)),
		Window:         config.Duration("CARDTEST_WINDOW", 10*time.Minute),
	}
}

// Enabled reports whether the thresholds are usable.
func (c CardTesting) Enabled() bool { return c.MinCount > 0 && c.Window > 0 }

// IsSmall reports whether a payment of amountMinor counts towards the rule.
func (c CardTesting) IsSmall(amountMinor int64) bool { return amountMinor <= c.MaxAmountMinor }

// Score returns the case score, from 0 to 100, for count small payments in the
// window, and whether the rule fires. Reaching MinCount scores 60 and every
// further payment adds 5, capped at 100.
func (c CardTesting) Score(count int) (score int, fires bool) {
	if count < c.MinCount {
		return 0, false
	}
	return min(100, 60+5*(count-c.MinCount)), true
}

// DeviceSharing flags an account used from an unusual number of distinct
// devices. Payments without a device_id contribute nothing: they are neither
// counted as a device nor can they make the rule fire.
type DeviceSharing struct {
	// MaxDevices is the most distinct devices an account may use inside Window;
	// one more fires the rule.
	MaxDevices int
	// Window is how far back a device sighting counts.
	Window time.Duration
}

// DeviceSharingFromEnv reads DEVICE_MAX_DEVICES (3) and DEVICE_WINDOW (1h).
func DeviceSharingFromEnv() DeviceSharing {
	return DeviceSharing{
		MaxDevices: config.Int("DEVICE_MAX_DEVICES", 3),
		Window:     config.Duration("DEVICE_WINDOW", time.Hour),
	}
}

// Enabled reports whether the thresholds are usable.
func (d DeviceSharing) Enabled() bool { return d.MaxDevices > 0 && d.Window > 0 }

// Score returns the case score for distinct devices seen inside the window, and
// whether the rule fires. More than MaxDevices scores 60, plus 10 per further
// device, capped at 100.
func (d DeviceSharing) Score(distinct int) (score int, fires bool) {
	if distinct <= d.MaxDevices {
		return 0, false
	}
	return min(100, 60+10*(distinct-d.MaxDevices-1)), true
}

// VelocityBurst flags an account whose payment rate in a short window far
// exceeds its normal rate. All payments count, whatever their size.
//
// The normal rate is the account's rate over the part of BaselineWindow that
// precedes ShortWindow: (payments in baseline - payments in short) divided by
// (BaselineWindow - ShortWindow). The rule fires when the short window holds at
// least MinCount payments and its rate is at least Factor times the normal rate.
// An account with no earlier history has a normal rate of zero, so MinCount is
// the only guard for it; set it above what an ordinary account does in
// ShortWindow.
type VelocityBurst struct {
	// ShortWindow is the window whose rate is tested.
	ShortWindow time.Duration
	// BaselineWindow is the longer window that includes ShortWindow and defines
	// the normal rate. It must be longer than ShortWindow.
	BaselineWindow time.Duration
	// Factor is how many times the normal rate the short rate must reach.
	Factor float64
	// MinCount is the floor on payments in ShortWindow, so new or quiet accounts
	// do not trigger on a handful of payments.
	MinCount int
}

// VelocityBurstFromEnv reads BURST_SHORT_WINDOW (1m), BURST_BASELINE_WINDOW
// (10m), BURST_FACTOR (5) and BURST_MIN_COUNT (40).
func VelocityBurstFromEnv() VelocityBurst {
	return VelocityBurst{
		ShortWindow:    config.Duration("BURST_SHORT_WINDOW", time.Minute),
		BaselineWindow: config.Duration("BURST_BASELINE_WINDOW", 10*time.Minute),
		Factor:         config.Float("BURST_FACTOR", 5),
		MinCount:       config.Int("BURST_MIN_COUNT", 40),
	}
}

// Enabled reports whether the thresholds are usable.
func (v VelocityBurst) Enabled() bool {
	return v.ShortWindow > 0 && v.BaselineWindow > v.ShortWindow && v.Factor > 0 && v.MinCount > 0
}

// Score returns the case score for short payments in ShortWindow and baseline
// payments in BaselineWindow (short is included in baseline), and whether the
// rule fires. Reaching the threshold scores 60, plus one per payment above
// MinCount, capped at 100.
func (v VelocityBurst) Score(short, baseline int) (score int, fires bool) {
	if !v.Enabled() || short < v.MinCount {
		return 0, false
	}
	earlier := max(baseline-short, 0)
	rest := float64(v.BaselineWindow - v.ShortWindow)
	// short/ShortWindow >= Factor * earlier/rest, cross-multiplied to stay exact.
	if float64(short)*rest < v.Factor*float64(earlier)*float64(v.ShortWindow) {
		return 0, false
	}
	return min(100, 60+short-v.MinCount), true
}
