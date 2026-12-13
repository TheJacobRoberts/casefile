package ingest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

const maxBodyBytes = 64 << 10

// Publisher publishes one record to the payments topic. It must return nil
// only once the record is durably acknowledged.
type Publisher interface {
	Publish(ctx context.Context, key, value []byte) error
}

// Handler serves the ingest HTTP API.
type Handler struct {
	pub    Publisher
	log    *slog.Logger
	now    func() time.Time
	reqs   *prometheus.CounterVec
	dur    prometheus.Histogram
	failed prometheus.Counter
}

// NewHandler builds the ingest HTTP handler and registers its metrics on reg.
func NewHandler(pub Publisher, log *slog.Logger, reg *prometheus.Registry) http.Handler {
	h := &Handler{
		pub: pub,
		log: log,
		now: time.Now,
		reqs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ingest_requests_total",
			Help: "Payment ingest requests by HTTP status.",
		}, []string{"status"}),
		dur: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "ingest_request_duration_seconds",
			Help:    "Payment ingest request latency.",
			Buckets: prometheus.DefBuckets,
		}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ingest_publish_failures_total",
			Help: "Payment events that could not be published to Kafka.",
		}),
	}
	reg.MustRegister(h.reqs, h.dur, h.failed)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/payments", h.postPayment)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}

type acceptedResponse struct {
	EventID   string `json:"event_id"`
	AccountID string `json:"account_id"`
	Status    string `json:"status"`
}

type errorResponse struct {
	Error  string       `json:"error"`
	Fields []FieldError `json:"fields,omitempty"`
}

func (h *Handler) postPayment(w http.ResponseWriter, r *http.Request) {
	start := h.now()
	status := h.handle(w, r)
	h.reqs.WithLabelValues(strconv.Itoa(status)).Inc()
	h.dur.Observe(h.now().Sub(start).Seconds())
}

func (h *Handler) handle(w http.ResponseWriter, r *http.Request) int {
	var req PaymentRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return h.write(w, http.StatusBadRequest, errorResponse{Error: "invalid JSON body: " + err.Error()})
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return h.write(w, http.StatusBadRequest, errorResponse{Error: "invalid JSON body: unexpected data after object"})
	}
	// Trim so " acc-1" and "acc-1" cannot land on different partition keys.
	req.AccountID = strings.TrimSpace(req.AccountID)
	if errs := req.Validate(); len(errs) > 0 {
		return h.write(w, http.StatusUnprocessableEntity, errorResponse{Error: "validation failed", Fields: errs})
	}

	now := h.now().UTC()
	occurred := now
	if req.OccurredAt != nil {
		occurred = req.OccurredAt.UTC()
	}
	id, err := newEventID()
	if err != nil {
		h.log.ErrorContext(r.Context(), "generate event id", "error", err)
		return h.write(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
	}
	ev := &paymentsv1.PaymentEvent{
		EventId:     id,
		TenantId:    tenant.NorthwindPay,
		AccountId:   req.AccountID,
		AmountMinor: req.AmountMinor,
		Currency:    req.Currency,
		DeviceId:    req.DeviceID,
		OccurredAt:  timestamppb.New(occurred),
		IngestedAt:  timestamppb.New(now),
	}
	payload, err := proto.Marshal(ev)
	if err != nil {
		h.log.ErrorContext(r.Context(), "marshal payment event", "error", err)
		return h.write(w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
	}
	if err := h.pub.Publish(r.Context(), []byte(ev.AccountId), payload); err != nil {
		h.failed.Inc()
		h.log.ErrorContext(r.Context(), "publish payment event", "event_id", id, "account_id", ev.AccountId, "error", err)
		return h.write(w, http.StatusServiceUnavailable, errorResponse{Error: "could not publish event; retry"})
	}
	h.log.InfoContext(r.Context(), "payment accepted", "event_id", id, "account_id", ev.AccountId, "tenant_id", ev.TenantId)
	return h.write(w, http.StatusAccepted, acceptedResponse{EventID: id, AccountID: ev.AccountId, Status: "accepted"})
}

func (h *Handler) write(w http.ResponseWriter, status int, body any) int {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.log.Error("write response", "error", err)
	}
	return status
}

func newEventID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
