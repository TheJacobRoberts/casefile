package rules

import (
	"testing"
	"time"
)

func TestCardTestingScore(t *testing.T) {
	rule := CardTesting{MinCount: 5, MaxAmountMinor: 500}
	tests := []struct {
		name      string
		count     int
		wantScore int
		wantFires bool
	}{
		{"none", 0, 0, false},
		{"just under", 4, 0, false},
		{"at threshold", 5, 60, true},
		{"one over", 6, 65, true},
		{"capped", 50, 100, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			score, fires := rule.Score(tt.count)
			if score != tt.wantScore || fires != tt.wantFires {
				t.Errorf("Score(%d) = %d, %v; want %d, %v", tt.count, score, fires, tt.wantScore, tt.wantFires)
			}
		})
	}
}

func TestCardTestingIsSmall(t *testing.T) {
	rule := CardTesting{MaxAmountMinor: 500}
	for amount, want := range map[int64]bool{1: true, 500: true, 501: false} {
		if got := rule.IsSmall(amount); got != want {
			t.Errorf("IsSmall(%d) = %v, want %v", amount, got, want)
		}
	}
}

func TestDeviceSharingScore(t *testing.T) {
	rule := DeviceSharing{MaxDevices: 3, Window: time.Hour}
	tests := []struct {
		name      string
		distinct  int
		wantScore int
		wantFires bool
	}{
		{"no devices", 0, 0, false},
		{"at the limit", 3, 0, false},
		{"one over", 4, 60, true},
		{"two over", 5, 70, true},
		{"capped", 40, 100, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			score, fires := rule.Score(tt.distinct)
			if score != tt.wantScore || fires != tt.wantFires {
				t.Errorf("Score(%d) = %d, %v; want %d, %v", tt.distinct, score, fires, tt.wantScore, tt.wantFires)
			}
		})
	}
}

func TestVelocityBurstScore(t *testing.T) {
	// Short 1m, rest of baseline 10m; normal rate is 1 per minute per 10 earlier.
	rule := VelocityBurst{ShortWindow: time.Minute, BaselineWindow: 11 * time.Minute, Factor: 5, MinCount: 10}
	tests := []struct {
		name            string
		short, baseline int
		wantScore       int
		wantFires       bool
	}{
		{"idle", 0, 0, 0, false},
		{"below the floor, no history", 9, 9, 0, false},
		{"at the floor, no history", 10, 10, 60, true},
		{"above the floor adds", 15, 15, 65, true},
		{"floor met but rate normal", 10, 110, 0, false}, // earlier 100 over 10m
		{"exactly the factor", 10, 30, 60, true},         // earlier 20 -> 2/min, short 10/min = 5x
		{"just under the factor", 10, 31, 0, false},      // earlier 21
		{"exactly the factor, capped", 50, 150, 100, true},
		{"just under the factor, high count", 49, 149, 0, false},
		{"baseline smaller than short is clamped", 12, 3, 62, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			score, fires := rule.Score(tt.short, tt.baseline)
			if score != tt.wantScore || fires != tt.wantFires {
				t.Errorf("Score(%d, %d) = %d, %v; want %d, %v", tt.short, tt.baseline, score, fires, tt.wantScore, tt.wantFires)
			}
		})
	}
}

func TestVelocityBurstEnabled(t *testing.T) {
	ok := VelocityBurst{ShortWindow: time.Minute, BaselineWindow: 10 * time.Minute, Factor: 5, MinCount: 1}
	if !ok.Enabled() {
		t.Fatal("valid rule not enabled")
	}
	bad := ok
	bad.BaselineWindow = time.Minute
	if bad.Enabled() {
		t.Error("baseline equal to short window enabled")
	}
	if s, f := (VelocityBurst{}).Score(1000, 1000); f || s != 0 {
		t.Error("zero rule fired")
	}
}
