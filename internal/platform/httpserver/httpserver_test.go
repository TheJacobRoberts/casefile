package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/TheJacobRoberts/casefile/internal/platform/httpserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/telemetry/testtrace"
)

// Server spans are named for the matched route pattern, not the URL, so IDs
// never reach span names; scrapes and unmatched requests are handled sanely.
func TestSpansAreNamedByRoutePattern(t *testing.T) {
	spans := testtrace.Install(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/cases/{id}/events", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	srv := httptest.NewServer(httpserver.Traced(mux))
	defer srv.Close()

	for _, path := range []string{"/v1/cases/0b9c2f4e-1111-4222-8333-444455556666/events", "/healthz", "/nowhere/9f8e"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	var names []string
	for _, s := range spans.Ended() {
		names = append(names, s.Name())
	}
	want := []string{"GET /v1/cases/{id}/events", "GET"} // healthz is not traced
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] {
		t.Errorf("span names = %v, want %v", names, want)
	}
}

// Requests are labelled by the matched route pattern, including through a
// nested mux, and requests that match nothing share one fixed label.
func TestInstrumentLabelsByRoutePattern(t *testing.T) {
	inner := http.NewServeMux()
	inner.HandleFunc("GET /v1/cases/{id}/events", func(http.ResponseWriter, *http.Request) {})
	inner.HandleFunc("POST /v1/cases/{id}/close", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusConflict) })
	inner.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	outer := http.NewServeMux()
	outer.Handle("/", inner)
	reg := prometheus.NewRegistry()
	srv := httptest.NewServer(httpserver.Instrument(reg, outer))
	defer srv.Close()

	do := func(method, path string) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	do("GET", "/v1/cases/aaa/events")
	do("GET", "/v1/cases/bbb/events")
	do("POST", "/v1/cases/ccc/close")
	do("GET", "/nowhere/9f8e")
	do("GET", "/nowhere/1234")
	do("GET", "/healthz")

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	histRoutes := map[string]uint64{}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			lbl := map[string]string{}
			for _, l := range m.GetLabel() {
				lbl[l.GetName()] = l.GetValue()
			}
			switch mf.GetName() {
			case "http_server_requests_total":
				got[lbl["route"]+" "+lbl["code"]] = m.GetCounter().GetValue()
			case "http_server_request_duration_seconds":
				histRoutes[lbl["route"]] = m.GetHistogram().GetSampleCount()
			}
		}
	}
	want := map[string]float64{
		"GET /v1/cases/{id}/events 200": 2,
		"POST /v1/cases/{id}/close 409": 1,
		"unmatched 404":                 2,
	}
	if len(got) != len(want) {
		t.Errorf("series = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}
	if histRoutes["GET /v1/cases/{id}/events"] != 2 || histRoutes["unmatched"] != 2 || len(histRoutes) != 3 {
		t.Errorf("histogram counts = %v", histRoutes)
	}
}
