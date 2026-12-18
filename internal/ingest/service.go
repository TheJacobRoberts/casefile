package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/idempotency"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

const maxKeyLen = 255

// eventIDNamespace scopes the UUIDv5 event ids derived by ingest.
var eventIDNamespace = uuid.MustParse("6f1c2c52-5d0e-4c53-9a43-2f6f4a0b7e11")

// Errors returned by Submit. Callers map them to their transport's codes.
var (
	// ErrInvalidKey: the idempotency key is missing or malformed.
	ErrInvalidKey = errors.New("idempotency key must be 1 to 255 characters")
	// ErrConflict: the key was already used with a different payload.
	ErrConflict = errors.New("idempotency key was already used with a different payload")
	// ErrUnavailable: the publish or the key store failed; retry with the same key.
	ErrUnavailable = errors.New("service unavailable; retry")
)

// ValidationError lists the invalid fields of a request.
type ValidationError struct{ Fields []FieldError }

func (e *ValidationError) Error() string { return "validation failed" }

// Result is the protocol-neutral outcome of an accepted payment.
type Result struct {
	EventID   string
	AccountID string
	// Replayed is true when the key had already completed and nothing was published.
	Replayed bool
}

// Service is the transport-neutral idempotent ingest flow, shared by HTTP and
// any other front end.
//
// Submit reserves the key (pending, with the payload hash and the event id)
// before publishing, so a different payload under the same key is rejected
// even when an earlier publish failed ambiguously and may still land. The
// record is marked complete only after a successful publish; only complete
// records are replayed. A pending record with the same payload proceeds to
// publish again under the same event id.
type Service struct {
	pub            Publisher
	store          idempotency.Store
	log            *slog.Logger
	now            func() time.Time
	publishFailed  prometheus.Counter
	recordFailures prometheus.Counter
	payments       *prometheus.CounterVec
}

// NewService builds the service and registers its metrics on reg.
func NewService(pub Publisher, store idempotency.Store, log *slog.Logger, reg prometheus.Registerer) *Service {
	s := &Service{
		pub:   pub,
		store: store,
		log:   log,
		now:   time.Now,
		publishFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ingest_publish_failures_total",
			Help: "Payment events that could not be published to Kafka.",
		}),
		recordFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ingest_idempotency_record_failures_total",
			Help: "Payments published successfully whose idempotency record could not be marked complete.",
		}),
		payments: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ingest_payments_total",
			Help: "Payment submissions by transport (http, grpc) and result (accepted, replayed, invalid, conflict, unavailable, error).",
		}, []string{"transport", "result"}),
	}
	reg.MustRegister(s.publishFailed, s.recordFailures, s.payments)
	for _, t := range []string{TransportHTTP, TransportGRPC} {
		for _, r := range []string{ResultAccepted, ResultReplayed, ResultInvalid, ResultConflict, ResultUnavailable, ResultError} {
			s.payments.WithLabelValues(t, r)
		}
	}
	return s
}

// Transports and results labelling ingest_payments_total.
const (
	TransportHTTP = "http"
	TransportGRPC = "grpc"

	ResultAccepted    = "accepted"
	ResultReplayed    = "replayed"
	ResultInvalid     = "invalid"
	ResultConflict    = "conflict"
	ResultUnavailable = "unavailable"
	ResultError       = "error"
)

// Count records the outcome of one submission on ingest_payments_total. Each
// transport calls it once per request with Submit's results. Both use the same
// result vocabulary, which keeps the metric comparable across transports,
// unlike HTTP status codes and gRPC codes.
func (s *Service) Count(transport string, res Result, err error) {
	var verr *ValidationError
	result := ResultAccepted
	switch {
	case err == nil && res.Replayed:
		result = ResultReplayed
	case err == nil:
	case errors.Is(err, ErrInvalidKey), errors.As(err, &verr):
		result = ResultInvalid
	case errors.Is(err, ErrConflict):
		result = ResultConflict
	case errors.Is(err, ErrUnavailable):
		result = ResultUnavailable
	default:
		result = ResultError
	}
	s.payments.WithLabelValues(transport, result).Inc()
}

// CountInvalid records a request the transport rejected before Submit.
func (s *Service) CountInvalid(transport string) {
	s.payments.WithLabelValues(transport, ResultInvalid).Inc()
}

// Submit validates, deduplicates and publishes one payment. It returns
// ErrInvalidKey, *ValidationError, ErrConflict or ErrUnavailable for expected
// failures; any other error is internal.
func (s *Service) Submit(ctx context.Context, key string, req PaymentRequest) (Result, error) {
	if key == "" || len(key) > maxKeyLen {
		return Result{}, ErrInvalidKey
	}
	// Trim so " acc-1" and "acc-1" cannot land on different partition keys.
	req.AccountID = strings.TrimSpace(req.AccountID)
	if errs := req.Validate(); len(errs) > 0 {
		return Result{}, &ValidationError{Fields: errs}
	}
	reqHash, err := hashRequest(req)
	if err != nil {
		return Result{}, fmt.Errorf("hash request: %w", err)
	}
	id := newEventID(tenant.NorthwindPay, key)

	existing, err := s.store.Reserve(ctx, tenant.NorthwindPay, key,
		idempotency.Record{RequestHash: reqHash, EventID: id, AccountID: req.AccountID})
	if err != nil {
		s.log.ErrorContext(ctx, "reserve idempotency key", "error", err)
		return Result{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if existing != nil {
		if existing.RequestHash != reqHash {
			return Result{}, ErrConflict
		}
		if existing.Status == idempotency.Complete {
			return Result{EventID: existing.EventID, AccountID: existing.AccountID, Replayed: true}, nil
		}
		// Pending with the same payload: an earlier attempt's outcome is
		// unknown. Publish again under the same event id.
	}

	now := s.now().UTC()
	occurred := now
	if req.OccurredAt != nil {
		occurred = req.OccurredAt.UTC()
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
		return Result{}, fmt.Errorf("marshal payment event: %w", err)
	}
	if err := s.pub.Publish(ctx, []byte(ev.AccountId), payload); err != nil {
		s.publishFailed.Inc()
		s.log.ErrorContext(ctx, "publish payment event", "event_id", id, "account_id", ev.AccountId, "error", err)
		return Result{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	s.log.InfoContext(ctx, "payment accepted", "event_id", id, "account_id", ev.AccountId, "tenant_id", ev.TenantId)

	if err := s.store.Complete(ctx, tenant.NorthwindPay, key, reqHash); err != nil {
		// The event is published, so the request succeeded. The key stays
		// pending: a retry with the same payload republishes the same event id,
		// which dedupe absorbs.
		s.recordFailures.Inc()
		s.log.ErrorContext(ctx, "complete idempotency record", "event_id", id, "error", err)
	}
	return Result{EventID: id, AccountID: ev.AccountId}, nil
}

// hashRequest fingerprints the normalised request. Account ID is already
// trimmed and occurred_at is normalised to UTC, so equivalent payloads match.
func hashRequest(req PaymentRequest) (string, error) {
	if req.OccurredAt != nil {
		t := req.OccurredAt.UTC()
		req.OccurredAt = &t
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// newEventID derives the event id from (tenant, idempotency key) as a UUIDv5,
// so every attempt for the same key carries the same id.
func newEventID(tenantID, key string) string {
	return uuid.NewSHA1(eventIDNamespace, []byte(tenantID+"\x00"+key)).String()
}
