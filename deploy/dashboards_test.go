// Package deploy_test checks the committed Prometheus and Grafana files against
// the code, without Docker: a dashboard that queries a metric nothing registers
// would silently show "No data".
package deploy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/TheJacobRoberts/casefile/internal/casework"
	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/grpcserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/scoring"
	"github.com/TheJacobRoberts/casefile/internal/triage"
)

// catalogue is what the services' registries expose: every metric name, and
// which of them are histograms or summaries (only those have _bucket, _sum and
// _count series).
type catalogue struct {
	names      map[string]bool
	histograms map[string]bool
}

// recordingRegistry is a real registry that notes each registered collector's
// metric names (from Describe, so a vector with no children yet still counts)
// and kinds.
type recordingRegistry struct {
	*prometheus.Registry
	cat *catalogue
}

var fqNameRE = regexp.MustCompile(`fqName: "([^"]+)"`)

func (r *recordingRegistry) record(c prometheus.Collector) {
	descs := make(chan *prometheus.Desc, 64)
	go func() { c.Describe(descs); close(descs) }()
	for d := range descs {
		m := fqNameRE.FindStringSubmatch(d.String())
		if m == nil {
			continue
		}
		r.cat.names[m[1]] = true
		switch c.(type) {
		case *prometheus.HistogramVec, prometheus.Histogram, *prometheus.SummaryVec, prometheus.Summary:
			r.cat.histograms[m[1]] = true
		}
	}
}

func (r *recordingRegistry) Register(c prometheus.Collector) error {
	r.record(c)
	return r.Registry.Register(c)
}

func (r *recordingRegistry) MustRegister(cs ...prometheus.Collector) {
	for _, c := range cs {
		if err := r.Register(c); err != nil {
			panic(err)
		}
	}
}

// has reports whether a series name can exist: a registered metric, or the
// _bucket, _sum or _count series of a registered histogram or summary.
func (c *catalogue) has(series string) bool {
	if c.names[series] {
		return true
	}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(series, suffix); ok && c.histograms[base] {
			return true
		}
	}
	return series == "up" // added by Prometheus for every scrape
}

// registeredMetrics builds each service's metrics on a fresh registry the way
// its main does (the same constructors, plus the Go and process collectors) and
// returns what they define. Nothing connects: constructors only register.
func registeredMetrics(t *testing.T) *catalogue {
	t.Helper()
	cat := &catalogue{names: map[string]bool{}, histograms: map[string]bool{}}
	log := logging.New(io.Discard, "test")
	fresh := func() *recordingRegistry {
		r := &recordingRegistry{Registry: prometheus.NewRegistry(), cat: cat}
		r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
		return r
	}

	// ingest
	reg := fresh()
	svc := ingest.NewService(nil, nil, log, reg)
	grpcserver.New(reg)
	httpserver.Instrument(reg, ingest.NewHandler(svc, log, reg))

	// scorer
	reg = fresh()
	scoring.NewMetrics(reg)
	kafka.NewConsumerMetrics(reg)
	httpserver.Instrument(reg, http.NewServeMux())

	// backoffice
	reg = fresh()
	casework.NewPaymentProjector(nil, log, reg, 0)
	kafka.NewConsumerMetrics(reg)
	httpserver.Instrument(reg, casework.NewPostgresHandlerWithCap(nil, log, reg, 0))

	// triage-agent
	reg = fresh()
	triage.NewMetrics(reg)
	kafka.NewConsumerMetrics(reg)
	httpserver.Instrument(reg, http.NewServeMux())

	// outbox-relay (also runs the consumer lag monitor)
	reg = fresh()
	outbox.NewRelay(nil, nil, log, reg, 1, time.Second)
	lag, err := kafka.NewLagMonitor(reg, []string{"localhost:1"}, "payments.events", "g")
	if err != nil {
		t.Fatal(err)
	}
	lag.WatchSize(reg, "payments.events.dlq")
	lag.Close()
	httpserver.Instrument(reg, http.NewServeMux())
	return cat
}

var (
	stringRE   = regexp.MustCompile(`"[^"]*"`)
	matcherRE  = regexp.MustCompile(`\{[^}]*\}`)
	rangeRE    = regexp.MustCompile(`\[[^\]]*\]`)
	groupingRE = regexp.MustCompile(`\b(by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)`)
	identRE    = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*`)
)

// promQLKeywords are identifiers in an expression that are not metric names.
var promQLKeywords = map[string]bool{"or": true, "and": true, "unless": true, "bool": true, "offset": true}

// metricsIn returns the metric names an expression selects: identifiers that
// are not function calls, keywords, label names in grouping clauses or inside
// matchers. Series names are returned as written (including _bucket and so on).
func metricsIn(expr string) []string {
	e := stringRE.ReplaceAllString(expr, "")
	e = matcherRE.ReplaceAllString(e, "")
	e = rangeRE.ReplaceAllString(e, "")
	e = groupingRE.ReplaceAllString(e, "")
	var out []string
	for _, loc := range identRE.FindAllStringIndex(e, -1) {
		id := e[loc[0]:loc[1]]
		if rest := strings.TrimLeft(e[loc[1]:], " "); strings.HasPrefix(rest, "(") || promQLKeywords[id] {
			continue
		}
		out = append(out, id)
	}
	return out
}

// Names the code does not define are rejected, including look-alikes: a
// histogram suffix only counts on a histogram, and a bogus go_ name does not
// pass for a runtime metric.
func TestCatalogueRejectsNamesNothingRegisters(t *testing.T) {
	cat := registeredMetrics(t)
	tests := []struct {
		series string
		want   bool
	}{
		{"http_server_requests_total", true},
		{"http_server_request_duration_seconds_bucket", true},
		{"http_server_request_duration_seconds_count", true},
		{"scorer_rule_hits_total", true},
		{"casework_open_cases", true},
		{"kafka_consumer_group_lag", true},
		{"outbox_unpublished_rows", true},
		{"go_goroutines", true},
		{"process_cpu_seconds_total", true},
		{"up", true},
		{"scorer_rule_hits_total_count", false},
		{"ingest_payments_total_bucket", false},
		{"go_bogus_metric", false},
		{"nothing_registered", false},
	}
	for _, tt := range tests {
		if got := cat.has(tt.series); got != tt.want {
			t.Errorf("has(%q) = %v, want %v", tt.series, got, tt.want)
		}
	}
}

func TestMetricsInExtractsOnlyMetricNames(t *testing.T) {
	tests := []struct{ expr, want string }{
		{`sum by (job) (rate(http_server_requests_total[1m]))`, "http_server_requests_total"},
		{`sum(rate(a_total{job="ingest",code=~"5.."}[1m])) or vector(0)`, "a_total"},
		{`histogram_quantile(0.95, sum by (le, route) (rate(d_seconds_bucket{job="x"}[$__rate_interval])))`, "d_seconds_bucket"},
		{`x_rows / on (job) y_rows`, "x_rows,y_rows"},
		{`up`, "up"},
	}
	for _, tt := range tests {
		if got := strings.Join(metricsIn(tt.expr), ","); got != tt.want {
			t.Errorf("metricsIn(%q) = %q, want %q", tt.expr, got, tt.want)
		}
	}
}

type target struct {
	Expr string `json:"expr"`
}

type panel struct {
	ID         int      `json:"id"`
	Title      string   `json:"title"`
	Type       string   `json:"type"`
	Targets    []target `json:"targets"`
	Datasource struct {
		UID string `json:"uid"`
	} `json:"datasource"`
	Panels []panel `json:"panels"`
}

type dashboard struct {
	UID    string  `json:"uid"`
	Title  string  `json:"title"`
	Panels []panel `json:"panels"`
}

// Every committed dashboard parses, has a uid and a title, unique panel ids, a
// provisioned datasource on each panel with queries, and queries only metrics
// the code registers.
func TestDashboardsParseAndQueryRegisteredMetrics(t *testing.T) {
	files, err := filepath.Glob("grafana/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no dashboards found (err %v)", err)
	}
	registered := registeredMetrics(t)
	for _, f := range files {
		raw, err := os.ReadFile(f) //nolint:gosec // repo file
		if err != nil {
			t.Fatal(err)
		}
		var d dashboard
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if d.UID == "" || d.Title == "" || len(d.Panels) == 0 {
			t.Errorf("%s: needs uid, title and panels", f)
		}
		seenIDs := map[int]bool{}
		used := map[string]bool{}
		var walk func(ps []panel)
		walk = func(ps []panel) {
			for _, p := range ps {
				if seenIDs[p.ID] {
					t.Errorf("%s: duplicate panel id %d", f, p.ID)
				}
				seenIDs[p.ID] = true
				if len(p.Targets) > 0 && p.Datasource.UID != "prometheus" {
					t.Errorf("%s: panel %q datasource uid = %q, want the provisioned \"prometheus\"", f, p.Title, p.Datasource.UID)
				}
				for _, tg := range p.Targets {
					if strings.TrimSpace(tg.Expr) == "" {
						t.Errorf("%s: panel %q has an empty query", f, p.Title)
					}
					ms := metricsIn(tg.Expr)
					if len(ms) == 0 {
						t.Errorf("%s: panel %q query %q selects no metric", f, p.Title, tg.Expr)
					}
					for _, m := range ms {
						used[m] = true
						for _, suffix := range []string{"_bucket", "_sum", "_count"} {
							if base, ok := strings.CutSuffix(m, suffix); ok && registered.histograms[base] {
								used[base] = true
							}
						}
						if !registered.has(m) {
							t.Errorf("%s: panel %q queries %q, which no code registers", f, p.Title, m)
						}
					}
				}
				walk(p.Panels)
			}
		}
		walk(d.Panels)

		// The ticket's headline signals must all be on the overview dashboard.
		if d.UID == "casefile-overview" {
			var missing []string
			for _, m := range []string{
				"http_server_requests_total", "http_server_request_duration_seconds", "grpc_server_requests_total",
				"ingest_payments_total", "kafka_consumer_group_lag", "outbox_unpublished_rows",
				"outbox_oldest_unpublished_age_seconds", "scorer_rule_hits_total", "scorer_cases_total",
				"casework_open_cases", "casework_case_resolution_seconds", "casework_actions_total", "up",
				"triage_model_cost_usd_total", "triage_case_cost_usd", "triage_model_tokens_total", "triage_model_errors_total",
			} {
				if !used[m] {
					missing = append(missing, m)
				}
			}
			sort.Strings(missing)
			if len(missing) > 0 {
				t.Errorf("%s: overview does not chart %v", f, missing)
			}
		}
	}
}

// Prometheus scrapes each service's HTTP port, and Grafana is provisioned with
// the datasource uid the dashboards use and with the dashboards directory.
func TestProvisioningFilesAgree(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p) //nolint:gosec // repo file
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	prom := read("prometheus/prometheus.yml")
	for _, target := range []string{"ingest:8080", "scorer:8082", "backoffice:8081", "outbox-relay:8083"} {
		if !strings.Contains(prom, `"`+target+`"`) {
			t.Errorf("prometheus.yml does not scrape %s", target)
		}
	}
	if ds := read("grafana/provisioning/datasources/prometheus.yml"); !strings.Contains(ds, "uid: prometheus") || !strings.Contains(ds, "http://prometheus:9090") {
		t.Errorf("datasource must have uid prometheus and point at the compose service:\n%s", ds)
	}
	if p := read("grafana/provisioning/dashboards/dashboards.yml"); !strings.Contains(p, "/var/lib/grafana/dashboards") {
		t.Errorf("dashboard provider path:\n%s", p)
	}
}
