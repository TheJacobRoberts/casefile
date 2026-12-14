package ingest_test

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
	"github.com/TheJacobRoberts/casefile/internal/platform/testsupport"
)

// ingest_payments_total counts submissions with one result vocabulary on both
// transports, and every series exists (at zero) before any traffic.
func TestPaymentsTotalCountsBothTransports(t *testing.T) {
	reg := prometheus.NewRegistry()
	log := logging.New(io.Discard, "test")
	svc := ingest.NewService(&capturePublisher{}, newMemStore(), log, reg)
	c := startGRPC(t, svc, reg)
	httpSrv := httptest.NewServer(ingest.NewHandler(svc, log, reg))
	defer httpSrv.Close()
	val := func(transport, result string) float64 {
		return testsupport.MetricValue(t, reg, "ingest_payments_total", map[string]string{"transport": transport, "result": result})
	}
	if got := val("grpc", "accepted"); got != 0 {
		t.Fatalf("grpc accepted before traffic = %v, want 0", got)
	}

	postKey(t, httpSrv.URL, "m-1", payloadFor(100)) // accepted
	postKey(t, httpSrv.URL, "m-1", payloadFor(100)) // replayed
	postKey(t, httpSrv.URL, "m-1", payloadFor(101)) // conflict
	postKey(t, httpSrv.URL, "m-2", `{not json`)     // invalid
	if _, err := submit(t, c, "m-3", grpcPayment(100)); err != nil {
		t.Fatal(err)
	}
	if _, err := submit(t, c, "m-3", grpcPayment(100)); err != nil { // replayed
		t.Fatal(err)
	}
	_, _ = submit(t, c, "m-4", &paymentsv1.SubmitPaymentRequest{}) // invalid

	for _, c := range []struct {
		transport, result string
		want              float64
	}{
		{"http", "accepted", 1}, {"http", "replayed", 1}, {"http", "conflict", 1}, {"http", "invalid", 1},
		{"grpc", "accepted", 1}, {"grpc", "replayed", 1}, {"grpc", "invalid", 1}, {"grpc", "conflict", 0},
	} {
		if got := val(c.transport, c.result); got != c.want {
			t.Errorf("ingest_payments_total{%s,%s} = %v, want %v", c.transport, c.result, got, c.want)
		}
	}
}
