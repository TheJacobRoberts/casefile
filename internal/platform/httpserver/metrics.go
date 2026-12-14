package httpserver

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// UnmatchedRoute is the route label for a request no route matched, so scans
// and typos cannot create label values.
const UnmatchedRoute = "unmatched"

// Instrument wraps h so every request is counted in
// http_server_requests_total{route,code} and timed in
// http_server_request_duration_seconds{route}, registered on reg.
//
// The route label is the mux pattern that matched ("GET /v1/cases/{id}"), read
// from r.Pattern after the handler has run, never the URL path, so it is bounded
// by the number of routes and carries no IDs. Requests no route matched get
// UnmatchedRoute. Scrapes and health checks (/metrics, /healthz) are not
// counted: they would swamp the rate with the monitoring's own traffic.
func Instrument(reg prometheus.Registerer, h http.Handler) http.Handler {
	reqs := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_server_requests_total",
		Help: "HTTP requests by matched route pattern and status code.",
	}, []string{"route", "code"})
	dur := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_server_request_duration_seconds",
		Help:    "HTTP request latency by matched route pattern.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route"})
	reg.MustRegister(reqs, dur)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" || r.URL.Path == "/healthz" {
			h.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		h.ServeHTTP(rec, r)
		// Muxes set r.Pattern on the request they are given (nested muxes
		// overwrite it, so the innermost match wins; no match clears it).
		route := r.Pattern
		if route == "" {
			route = UnmatchedRoute
		}
		code := rec.status
		if code == 0 {
			code = http.StatusOK
		}
		reqs.WithLabelValues(route, strconv.Itoa(code)).Inc()
		dur.WithLabelValues(route).Observe(time.Since(start).Seconds())
	})
}

// statusRecorder remembers the status code a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
