package casework

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
)

// Metrics are the backoffice's domain counters, observed once a request has
// succeeded (so they match what committed). Labels are kind, outcome and
// resolution only; never case, account or action IDs.
//
//	casework_actions_total{kind,outcome}     requested, approved, rejected, executed
//	casework_cases_closed_total{resolution}  fraud, legitimate
//	casework_case_resolution_seconds{resolution}  case age (created to closed) when closed
//
// An approval is two audited transitions that commit together, so it
// increments both approved and executed.
type Metrics struct {
	actions    *prometheus.CounterVec
	closed     *prometheus.CounterVec
	resolution *prometheus.HistogramVec
}

func newMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		actions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "casework_actions_total",
			Help: "Freeze and unfreeze actions by kind and outcome (requested, approved, rejected, executed).",
		}, []string{"kind", "outcome"}),
		closed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "casework_cases_closed_total",
			Help: "Cases closed, by resolution.",
		}, []string{"resolution"}),
		resolution: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "casework_case_resolution_seconds",
			Help: "Time from a case being opened to being closed, by resolution (a reopened case keeps its original start).",
			Buckets: []float64{60, 5 * 60, 15 * 60, 3600, 4 * 3600, 12 * 3600, 24 * 3600, 3 * 24 * 3600, 7 * 24 * 3600,
				14 * 24 * 3600},
		}, []string{"resolution"}),
	}
	reg.MustRegister(m.actions, m.closed, m.resolution)
	for _, k := range []string{"freeze", "unfreeze"} {
		for _, o := range []string{"requested", "approved", "rejected", "executed"} {
			m.actions.WithLabelValues(k, o)
		}
	}
	for _, r := range []string{"fraud", "legitimate"} {
		m.closed.WithLabelValues(r)
		m.resolution.WithLabelValues(r)
	}
	return m
}

func (m *Metrics) actionRequested(a Action) { m.actions.WithLabelValues(a.Kind, "requested").Inc() }

func (m *Metrics) actionDecided(a Action) {
	switch a.State {
	case "rejected":
		m.actions.WithLabelValues(a.Kind, "rejected").Inc()
	case "executed":
		m.actions.WithLabelValues(a.Kind, "approved").Inc()
		m.actions.WithLabelValues(a.Kind, "executed").Inc()
	}
}

func (m *Metrics) caseClosed(c Case) {
	if c.Resolution == nil {
		return
	}
	m.closed.WithLabelValues(*c.Resolution).Inc()
	m.resolution.WithLabelValues(*c.Resolution).Observe(max(c.UpdatedAt.Sub(c.CreatedAt), 0).Seconds())
}

// OpenCasesCollector exports casework_open_cases{rule}: cases not yet closed
// (open or in review), per rule, counted in Postgres when scraped. Every known
// rule is always present (0 when none), so a panel never goes blank.
type OpenCasesCollector struct {
	pool *pgxpool.Pool
	log  *slog.Logger
	desc *prometheus.Desc

	mu       sync.Mutex
	lastWarn time.Time
}

// NewOpenCasesCollector returns a collector reading from pool.
func NewOpenCasesCollector(pool *pgxpool.Pool, log *slog.Logger) *OpenCasesCollector {
	return &OpenCasesCollector{pool: pool, log: log, desc: prometheus.NewDesc(
		"casework_open_cases", "Cases not yet closed, by rule.", []string{"rule"}, nil)}
}

// Describe implements prometheus.Collector.
func (c *OpenCasesCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }

// Collect implements prometheus.Collector. On a query failure it emits nothing
// (a gap, not a misleading zero) and logs.
func (c *OpenCasesCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := sqlc.New(c.pool).CountUnclosedCasesByRule(ctx)
	if err != nil {
		c.warn(err)
		return
	}
	counts := map[string]float64{rules.CardTestingName: 0, rules.DeviceSharingName: 0, rules.VelocityBurstName: 0}
	for _, r := range rows {
		counts[r.Rule] = float64(r.Unclosed)
	}
	for rule, n := range counts {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, n, rule)
	}
}

// warn logs a failed count at most once a minute, so a database outage scraped
// every few seconds does not flood the log.
func (c *OpenCasesCollector) warn(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.lastWarn) < time.Minute {
		return
	}
	c.lastWarn = time.Now()
	c.log.Warn("count open cases for metrics", "error", err)
}
