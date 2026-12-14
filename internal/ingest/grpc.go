package ingest

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
)

// IdempotencyKeyMetadata is the gRPC request metadata key that carries the
// idempotency key, the counterpart of the HTTP IdempotencyKeyHeader. It is
// required on SubmitPayment.
const IdempotencyKeyMetadata = "idempotency-key"

// GRPCServer serves PaymentIngestService over the shared Service, so
// validation, idempotency and publishing are the same as over HTTP.
//
// Error mapping:
//
//   - ErrInvalidKey (or several key entries): InvalidArgument
//   - *ValidationError: InvalidArgument; the message lists "field: problem"
//     and a BadRequest detail carries one FieldViolation per field
//   - ErrConflict: AlreadyExists (the key is already taken by a different
//     payload)
//   - ErrUnavailable: Unavailable; retry with the same key and payload
//   - anything else: Internal
type GRPCServer struct {
	paymentsv1.UnimplementedPaymentIngestServiceServer
	svc *Service
	log *slog.Logger
}

// NewGRPCServer returns the gRPC front end for svc.
func NewGRPCServer(svc *Service, log *slog.Logger) *GRPCServer {
	return &GRPCServer{svc: svc, log: log}
}

// Register adds the service to s.
func (g *GRPCServer) Register(s grpc.ServiceRegistrar) {
	paymentsv1.RegisterPaymentIngestServiceServer(s, g)
}

// SubmitPayment implements paymentsv1.PaymentIngestServiceServer.
func (g *GRPCServer) SubmitPayment(ctx context.Context, in *paymentsv1.SubmitPaymentRequest) (*paymentsv1.SubmitPaymentResponse, error) {
	var key string
	if vals := metadata.ValueFromIncomingContext(ctx, IdempotencyKeyMetadata); len(vals) > 1 {
		g.svc.CountInvalid(TransportGRPC)
		return nil, status.Error(codes.InvalidArgument, "exactly one "+IdempotencyKeyMetadata+" metadata entry is allowed")
	} else if len(vals) == 1 {
		key = vals[0]
	}

	req := PaymentRequest{
		AccountID:   in.GetAccountId(),
		AmountMinor: in.GetAmountMinor(),
		Currency:    in.GetCurrency(),
		DeviceID:    in.GetDeviceId(),
	}
	if ts := in.GetOccurredAt(); ts != nil {
		if err := ts.CheckValid(); err != nil {
			// Never submit with the timestamp silently dropped. Report it
			// together with the other invalid fields.
			fields := append(req.Validate(), FieldError{Field: "occurred_at", Message: "is not a valid timestamp"})
			g.svc.CountInvalid(TransportGRPC)
			return nil, validationStatus(fields)
		}
		t := ts.AsTime()
		req.OccurredAt = &t
	}

	res, err := g.svc.Submit(ctx, key, req)
	g.svc.Count(TransportGRPC, res, err)
	if err != nil {
		return nil, g.mapError(ctx, err)
	}
	return &paymentsv1.SubmitPaymentResponse{EventId: res.EventID, AccountId: res.AccountID, Replayed: res.Replayed}, nil
}

func (g *GRPCServer) mapError(ctx context.Context, err error) error {
	var verr *ValidationError
	switch {
	case errors.Is(err, ErrInvalidKey):
		return status.Error(codes.InvalidArgument, IdempotencyKeyMetadata+" metadata is required (1 to 255 characters)")
	case errors.As(err, &verr):
		return validationStatus(verr.Fields)
	case errors.Is(err, ErrConflict):
		return status.Error(codes.AlreadyExists, ErrConflict.Error())
	case errors.Is(err, ErrUnavailable):
		return status.Error(codes.Unavailable, "could not publish event; retry with the same "+IdempotencyKeyMetadata)
	default:
		g.log.ErrorContext(ctx, "submit payment", "error", err)
		return status.Error(codes.Internal, "internal error")
	}
}

func validationStatus(fields []FieldError) error {
	msg := "validation failed"
	br := &errdetails.BadRequest{}
	for i, f := range fields {
		if i == 0 {
			msg += ": "
		} else {
			msg += "; "
		}
		msg += f.Error()
		br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{Field: f.Field, Description: f.Message})
	}
	st := status.New(codes.InvalidArgument, msg)
	if withDetails, err := st.WithDetails(br); err == nil {
		st = withDetails
	}
	return st.Err()
}
