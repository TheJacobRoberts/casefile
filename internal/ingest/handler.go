package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/TheJacobRoberts/casefile/internal/platform/metrics"
)

const maxBodyBytes = 64 << 10

// IdempotencyKeyHeader names the request header that carries the idempotency
// key. It is required on POST /v1/payments.
const IdempotencyKeyHeader = "Idempotency-Key"

// ReplayHeader is set to "true" on a response replayed from a stored record.
const ReplayHeader = "Idempotency-Replayed"

// Publisher publishes one record to the payments topic. It must return nil
// only once the record is durably acknowledged.
type Publisher interface {
	Publish(ctx context.Context, key, value []byte) error
}

// Handler serves the ingest HTTP API.
//
// POST /v1/payments requires an Idempotency-Key header (1 to 255 characters;
// missing or invalid is 400). Keys are scoped to the tenant. Outcomes:
//
//   - 202: published. The key is reserved before the publish and marked
//     complete only after it succeeded.
//   - 202 with Idempotency-Replayed: true: the key had completed with the same
//     payload; the original result is returned and nothing is published.
//   - 409: the key was seen with a different payload, whether its record is
//     pending or complete. Nothing is published.
//   - 503: the publish or the key store failed. Retry with the same key and
//     payload; the key stays reserved for that payload until it expires.
//
// The event_id is derived deterministically from (tenant, key), so a retry
// after an ambiguous 503 publishes the same event_id as a late copy of the
// first attempt, and downstream dedupe can match them.
type Handler struct {
	svc  *Service
	log  *slog.Logger
	now  func() time.Time
	reqs *prometheus.CounterVec
	dur  prometheus.Histogram
}

// NewHandler builds the ingest HTTP handler over svc and registers its HTTP
// metrics on reg. The Service is passed in so HTTP and gRPC share one Service
// and one registration of its metrics.
func NewHandler(svc *Service, log *slog.Logger, reg metrics.Registry) http.Handler {
	h := &Handler{
		svc: svc,
		log: log,
		now: time.Now,
		reqs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ingest_requests_total",
			Help: "Payment ingest requests by HTTP status. Kept for compatibility; prefer http_server_requests_total and ingest_payments_total.",
		}, []string{"status"}),
		dur: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "ingest_request_duration_seconds",
			Help:    "Payment ingest request latency.",
			Buckets: prometheus.DefBuckets,
		}),
	}
	reg.MustRegister(h.reqs, h.dur)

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
		h.svc.CountInvalid(TransportHTTP)
		return h.write(r.Context(), w, http.StatusBadRequest, errorResponse{Error: "invalid JSON body: " + err.Error()})
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		h.svc.CountInvalid(TransportHTTP)
		return h.write(r.Context(), w, http.StatusBadRequest, errorResponse{Error: "invalid JSON body: unexpected data after object"})
	}
	res, err := h.svc.Submit(r.Context(), r.Header.Get(IdempotencyKeyHeader), req)
	h.svc.Count(TransportHTTP, res, err)
	var verr *ValidationError
	switch {
	case err == nil:
		if res.Replayed {
			w.Header().Set(ReplayHeader, "true")
		}
		return h.write(r.Context(), w, http.StatusAccepted, acceptedResponse{EventID: res.EventID, AccountID: res.AccountID, Status: "accepted"})
	case errors.Is(err, ErrInvalidKey):
		return h.write(r.Context(), w, http.StatusBadRequest, errorResponse{Error: IdempotencyKeyHeader + " header is required (1 to 255 characters)"})
	case errors.As(err, &verr):
		return h.write(r.Context(), w, http.StatusUnprocessableEntity, errorResponse{Error: "validation failed", Fields: verr.Fields})
	case errors.Is(err, ErrConflict):
		return h.write(r.Context(), w, http.StatusConflict, errorResponse{Error: ErrConflict.Error()})
	case errors.Is(err, ErrUnavailable):
		return h.write(r.Context(), w, http.StatusServiceUnavailable, errorResponse{Error: "could not publish event; retry with the same " + IdempotencyKeyHeader})
	default:
		h.log.ErrorContext(r.Context(), "submit payment", "error", err)
		return h.write(r.Context(), w, http.StatusInternalServerError, errorResponse{Error: "internal error"})
	}
}

func (h *Handler) write(ctx context.Context, w http.ResponseWriter, status int, body any) int {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.log.ErrorContext(ctx, "write response", "error", err)
	}
	return status
}
