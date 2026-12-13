package scoring

import "testing"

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
