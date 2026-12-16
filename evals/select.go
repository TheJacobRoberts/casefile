package evals

import (
	"fmt"
	"slices"
	"strings"
)

// Modes.
const (
	ModeStub     = "stub"
	ModeRecorded = "recorded"
	ModeClaude   = "claude"
)

// DefaultLiveCap is how many cases a live run may use without an explicit flag.
const DefaultLiveCap = 15

// Selection says which cases to run.
type Selection struct {
	Mode string
	// IDs, if set, names the cases to run; otherwise the mode's default applies:
	// every case for the stub, every case with a recording for the recorded model,
	// and the live subset for claude.
	IDs []string
	// Max caps the number of cases (a stratified prefix for claude); 0 means the
	// mode's default: no cap for the stub and the recorded model, DefaultLiveCap
	// for claude.
	Max int
	// AllowLarge permits a claude run of more than DefaultLiveCap cases.
	AllowLarge bool
	// Recorded is the case IDs that have a recording (recorded mode).
	Recorded []string
}

// Select returns the cases to run, in a stable order.
func (s Selection) Select(all []Case) ([]Case, error) {
	byID := map[string]Case{}
	for _, c := range all {
		byID[c.ID] = c
	}
	var picked []Case
	if len(s.IDs) > 0 {
		for _, id := range s.IDs {
			c, ok := byID[id]
			if !ok {
				return nil, fmt.Errorf("unknown case %q", id)
			}
			picked = append(picked, c)
		}
	} else {
		switch s.Mode {
		case ModeStub:
			picked = all
		case ModeRecorded:
			for _, c := range all {
				if slices.Contains(s.Recorded, c.ID) {
					picked = append(picked, c)
				} else if c.Live {
					return nil, fmt.Errorf("case %s is in the live subset but has no recording: refresh the recordings (README.md) or remove it from the subset", c.ID)
				}
			}
			if len(picked) == 0 {
				return nil, fmt.Errorf("there are no recordings")
			}
		case ModeClaude:
			picked = stratified(all)
		default:
			return nil, fmt.Errorf("unknown model %q (stub, recorded or claude)", s.Mode)
		}
	}
	max := s.Max
	if max == 0 && s.Mode == ModeClaude {
		max = DefaultLiveCap
	}
	if max > 0 && len(picked) > max {
		if len(s.IDs) > 0 && s.Mode == ModeClaude {
			return nil, fmt.Errorf("%d cases named but -max-cases is %d: raise it deliberately", len(picked), max)
		}
		picked = picked[:max]
	}
	if s.Mode == ModeClaude && len(picked) > DefaultLiveCap && !s.AllowLarge {
		return nil, fmt.Errorf("a live run of %d cases is above the cap of %d: pass -allow-large-run to run it (it spends money)", len(picked), DefaultLiveCap)
	}
	return picked, nil
}

// stratified returns the live-subset cases interleaved by label (one clear
// fraud, one false positive, one ambiguous, and so on), so any prefix of it is
// stratified.
func stratified(all []Case) []Case {
	groups := map[string][]Case{}
	for _, c := range all {
		if c.Live {
			groups[c.Label] = append(groups[c.Label], c)
		}
	}
	var out []Case
	for i := 0; ; i++ {
		added := false
		for _, l := range Labels {
			if i < len(groups[l]) {
				out = append(out, groups[l][i])
				added = true
			}
		}
		if !added {
			return out
		}
	}
}

// IDsFlag splits a comma-separated list of case IDs.
func IDsFlag(s string) []string {
	var out []string
	for _, id := range strings.Split(s, ",") {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}
