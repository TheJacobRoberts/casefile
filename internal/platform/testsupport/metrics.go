package testsupport

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// MetricValue returns the value of the counter or gauge series called name whose
// labels include every pair in labels (a histogram yields its sample count).
// A missing series is 0, so a test can assert "did not move" without caring
// whether the series was pre-registered. It fails the test if reg cannot be
// gathered or more than one series matches.
func MetricValue(t testing.TB, reg prometheus.Gatherer, name string, labels map[string]string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	var total float64
	matches := 0
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	series:
		for _, m := range mf.GetMetric() {
			have := map[string]string{}
			for _, l := range m.GetLabel() {
				have[l.GetName()] = l.GetValue()
			}
			for k, v := range labels {
				if have[k] != v {
					continue series
				}
			}
			matches++
			switch {
			case m.GetCounter() != nil:
				total = m.GetCounter().GetValue()
			case m.GetGauge() != nil:
				total = m.GetGauge().GetValue()
			case m.GetHistogram() != nil:
				total = float64(m.GetHistogram().GetSampleCount())
			}
		}
	}
	if matches > 1 {
		t.Fatalf("metric %s%v matches %d series; add labels", name, labels, matches)
	}
	return total
}
