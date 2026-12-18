package scoring

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
)

// Results labelling scorer_events_processed_total.
const (
	ResultScored    = "scored"    // a new event, claimed and scored
	ResultDuplicate = "duplicate" // a redelivered event whose claim already existed
	ResultPoison    = "poison"    // unparseable or invalid; retried, never committed (one count per attempt)
	ResultError     = "error"     // a dependency failed; retried
)

// Metrics are the scorer's domain metrics. A nil *Metrics records nothing, so
// tests that do not care need not build one. Labels are result and rule name
// only; never account, case or event IDs.
type Metrics struct {
	events   *prometheus.CounterVec
	hits     *prometheus.CounterVec
	cases    *prometheus.CounterVec
	duration prometheus.Histogram
}

// NewMetrics registers the scorer's metrics on reg:
//
//	scorer_events_processed_total{result}   scored, duplicate, poison, error
//	scorer_rule_hits_total{rule}            rule hits on newly scored events
//	scorer_cases_total{rule,outcome}        opened, or absorbed into an open case
//	scorer_event_duration_seconds           time to score one event (Redis, claim, case writes)
//
// Every known result, rule and outcome starts at zero so rates and dashboards
// have a series before the first event.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "scorer_events_processed_total",
			Help: "Payment events handled by the scorer, by result. poison and error count attempts: a retried record counts each time.",
		}, []string{"result"}),
		hits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "scorer_rule_hits_total",
			Help: "Rule hits on newly scored events, by rule (duplicates do not count).",
		}, []string{"rule"}),
		cases: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "scorer_cases_total",
			Help: "Cases opened, or hits absorbed into an already open case, by rule.",
		}, []string{"rule", "outcome"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "scorer_event_duration_seconds",
			Help:    "Time to score one payment event, from parsed to committed claim.",
			Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
		}),
	}
	reg.MustRegister(m.events, m.hits, m.cases, m.duration)
	for _, r := range []string{ResultScored, ResultDuplicate, ResultPoison, ResultError} {
		m.events.WithLabelValues(r)
	}
	for _, rule := range []string{rules.CardTestingName, rules.DeviceSharingName, rules.VelocityBurstName} {
		m.hits.WithLabelValues(rule)
		m.cases.WithLabelValues(rule, "opened")
		m.cases.WithLabelValues(rule, "absorbed")
	}
	return m
}

// observe records one handled event: its outcome, how long it took, and for a
// scored event each hit and what it did to the cases.
func (m *Metrics) observe(start time.Time, err error, applied bool, hits []RuleHit, results []HitResult) {
	if m == nil {
		return
	}
	m.duration.Observe(time.Since(start).Seconds())
	switch {
	case errors.Is(err, ErrPoison):
		m.events.WithLabelValues(ResultPoison).Inc()
	case err != nil:
		m.events.WithLabelValues(ResultError).Inc()
	case !applied:
		m.events.WithLabelValues(ResultDuplicate).Inc()
	default:
		m.events.WithLabelValues(ResultScored).Inc()
		for i, h := range hits {
			m.hits.WithLabelValues(h.Rule).Inc()
			if i < len(results) {
				outcome := "absorbed"
				if results[i].Opened {
					outcome = "opened"
				}
				m.cases.WithLabelValues(h.Rule, outcome).Inc()
			}
		}
	}
}
