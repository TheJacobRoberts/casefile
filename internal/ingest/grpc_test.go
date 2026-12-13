package ingest_test

import (
	"context"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/ingest"
	"github.com/TheJacobRoberts/casefile/internal/platform/grpcserver"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/logging"
)

// startGRPC serves the ingest gRPC API over svc on a local port and returns a
// client. The server is stopped when the test ends.
func startGRPC(t *testing.T, svc *ingest.Service, reg *prometheus.Registry) paymentsv1.PaymentIngestServiceClient {
	t.Helper()
	srv := grpcserver.New(reg)
	ingest.NewGRPCServer(svc, logging.New(io.Discard, "test")).Register(srv)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return paymentsv1.NewPaymentIngestServiceClient(conn)
}

// submit calls SubmitPayment with the idempotency key in metadata (omitted
// when empty).
func submit(t *testing.T, c paymentsv1.PaymentIngestServiceClient, key string, req *paymentsv1.SubmitPaymentRequest) (*paymentsv1.SubmitPaymentResponse, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if key != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, ingest.IdempotencyKeyMetadata, key)
	}
	return c.SubmitPayment(ctx, req)
}

func grpcPayment(amount int64) *paymentsv1.SubmitPaymentRequest {
	return &paymentsv1.SubmitPaymentRequest{AccountId: "acc-1", AmountMinor: amount, Currency: "USD"}
}

func newTestService(pub ingest.Publisher, store idempotency.Store, reg *prometheus.Registry) *ingest.Service {
	return ingest.NewService(pub, store, logging.New(io.Discard, "test"), reg)
}

func TestGRPCSubmitPayment(t *testing.T) {
	pub := &capturePublisher{}
	reg := prometheus.NewRegistry()
	c := startGRPC(t, newTestService(pub, newMemStore(), reg), reg)

	first, err := submit(t, c, "g-1", grpcPayment(100))
	if err != nil || first.GetEventId() == "" || first.GetAccountId() != "acc-1" || first.GetReplayed() {
		t.Fatalf("first = %v, %v", first, err)
	}
	again, err := submit(t, c, "g-1", grpcPayment(100))
	if err != nil || again.GetEventId() != first.GetEventId() || !again.GetReplayed() {
		t.Fatalf("replay = %v, %v, want the original result with replayed", again, err)
	}
	if len(pub.keys) != 1 || pub.keys[0] != "acc-1" {
		t.Errorf("published keys = %q, want one acc-1", pub.keys)
	}

	_, err = submit(t, c, "g-1", grpcPayment(101))
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("different payload: %v, want AlreadyExists", err)
	}
	if len(pub.keys) != 1 {
		t.Errorf("published %d events, want 1", len(pub.keys))
	}
}

func TestGRPCValidationNamesTheFailingFields(t *testing.T) {
	pub := &capturePublisher{}
	reg := prometheus.NewRegistry()
	c := startGRPC(t, newTestService(pub, newMemStore(), reg), reg)

	_, err := submit(t, c, "g-bad", &paymentsv1.SubmitPaymentRequest{AmountMinor: -1, Currency: "XXX"})
	st := status.Convert(err)
	if st.Code() != codes.InvalidArgument {
		t.Fatalf("code = %v (%v), want InvalidArgument", st.Code(), err)
	}
	for _, f := range []string{"account_id", "amount_minor", "currency"} {
		if !strings.Contains(st.Message(), f) {
			t.Errorf("message %q does not name %s", st.Message(), f)
		}
	}
	var fields []string
	for _, d := range st.Details() {
		if br, ok := d.(*errdetails.BadRequest); ok {
			for _, v := range br.GetFieldViolations() {
				fields = append(fields, v.GetField())
			}
		}
	}
	if strings.Join(fields, ",") != "account_id,amount_minor,currency" {
		t.Errorf("BadRequest fields = %v", fields)
	}

	// A timestamp outside the valid range is reported, and never dropped.
	_, err = submit(t, c, "g-bad-ts", &paymentsv1.SubmitPaymentRequest{
		AccountId: "acc-1", AmountMinor: 1, Currency: "USD", OccurredAt: &timestamppb.Timestamp{Seconds: 1 << 40},
	})
	if st := status.Convert(err); st.Code() != codes.InvalidArgument || !strings.Contains(st.Message(), "occurred_at") {
		t.Errorf("bad timestamp: %v, want InvalidArgument naming occurred_at", err)
	}
	if len(pub.keys) != 0 {
		t.Errorf("published %d events for invalid requests", len(pub.keys))
	}
}

func TestGRPCInvalidKeyIsInvalidArgument(t *testing.T) {
	pub := &capturePublisher{}
	reg := prometheus.NewRegistry()
	c := startGRPC(t, newTestService(pub, newMemStore(), reg), reg)

	for name, key := range map[string]string{"missing": "", "too long": strings.Repeat("k", 256)} {
		if _, err := submit(t, c, key, grpcPayment(100)); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		}
	}
	ctx := metadata.AppendToOutgoingContext(context.Background(), ingest.IdempotencyKeyMetadata, "a", ingest.IdempotencyKeyMetadata, "b")
	if _, err := c.SubmitPayment(ctx, grpcPayment(100)); status.Code(err) != codes.InvalidArgument {
		t.Errorf("two keys: %v, want InvalidArgument", err)
	}
	if len(pub.keys) != 0 {
		t.Errorf("published %d events for rejected requests", len(pub.keys))
	}
}

func TestGRPCPublishFailureIsUnavailable(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := startGRPC(t, newTestService(failingPublisher{}, newMemStore(), reg), reg)
	if _, err := submit(t, c, "g-down", grpcPayment(100)); status.Code(err) != codes.Unavailable {
		t.Errorf("err = %v, want Unavailable", err)
	}
}

// A key first used over one transport replays over the other: both build the
// same PaymentRequest and share the Service.
func TestKeysAreSharedAcrossTransports(t *testing.T) {
	pub := &capturePublisher{}
	log := logging.New(io.Discard, "test")
	reg := prometheus.NewRegistry()
	svc := ingest.NewService(pub, newMemStore(), log, reg)
	c := startGRPC(t, svc, reg)
	httpSrv := httptest.NewServer(ingest.NewHandler(svc, log, reg))
	defer httpSrv.Close()

	// HTTP first, then gRPC.
	_, body, _ := postKey(t, httpSrv.URL, "x-http-first", `{"account_id":" acc-1","amount_minor":100,"currency":"USD","occurred_at":"2026-01-02T03:04:05.5+01:00"}`)
	res, err := submit(t, c, "x-http-first", &paymentsv1.SubmitPaymentRequest{
		AccountId: "acc-1", AmountMinor: 100, Currency: "USD",
		OccurredAt: timestamppb.New(time.Date(2026, 1, 2, 2, 4, 5, 500_000_000, time.UTC)),
	})
	if err != nil || !res.GetReplayed() || res.GetEventId() != eventIDOf(t, body) {
		t.Errorf("gRPC after HTTP = %v, %v, want a replay of %s", res, err, body)
	}

	// gRPC first, then HTTP.
	first, err := submit(t, c, "x-grpc-first", grpcPayment(200))
	if err != nil {
		t.Fatal(err)
	}
	status, body, h := postKey(t, httpSrv.URL, "x-grpc-first", payloadFor(200))
	if status != 202 || h.Get(ingest.ReplayHeader) != "true" || eventIDOf(t, body) != first.GetEventId() {
		t.Errorf("HTTP after gRPC = %d %s %v, want a replay of %s", status, body, h, first.GetEventId())
	}
	if status, _, _ := postKey(t, httpSrv.URL, "x-grpc-first", payloadFor(201)); status != 409 {
		t.Errorf("HTTP different payload = %d, want 409", status)
	}
	if len(pub.keys) != 2 {
		t.Errorf("published %d events, want 2", len(pub.keys))
	}
}

func TestGRPCRequestsAreCounted(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := startGRPC(t, newTestService(&capturePublisher{}, newMemStore(), reg), reg)
	if _, err := submit(t, c, "m-1", grpcPayment(100)); err != nil {
		t.Fatal(err)
	}
	_, _ = submit(t, c, "m-2", grpcPayment(-1))

	const want = `
# HELP grpc_server_requests_total gRPC requests by method and status code.
# TYPE grpc_server_requests_total counter
grpc_server_requests_total{code="InvalidArgument",method="/northwind.payments.v1.PaymentIngestService/SubmitPayment"} 1
grpc_server_requests_total{code="OK",method="/northwind.payments.v1.PaymentIngestService/SubmitPayment"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "grpc_server_requests_total"); err != nil {
		t.Error(err)
	}
	n, err := testutil.GatherAndCount(reg, "grpc_server_request_duration_seconds")
	if err != nil || n != 1 {
		t.Errorf("duration series = %d, %v, want 1", n, err)
	}
}
