package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
