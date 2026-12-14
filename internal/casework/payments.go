package casework

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
)

// DefaultPaymentCap is how many recent payments are kept per account.
const DefaultPaymentCap = 200

// ErrPoison marks a payment event that can never be projected: it does not
// parse or it fails validation. Handle returns it wrapped with the reason. It
// satisfies kafka.ErrPoison, so the consumer moves the record to
// payments.events.dlq and commits its offset (it is never dropped).
var ErrPoison = kafka.Poison("poison payment event")

// PaymentProjector builds the backoffice's read model of payments.events: each
// account's recent payments and the device-to-account links. It is the casework
// context's own consumer and shares nothing with the scorer but the topic and
// the event contract.
type PaymentProjector struct {
	pool      *pgxpool.Pool
	log       *slog.Logger
	keep      int
	processed *prometheus.CounterVec
}

// NewPaymentProjector returns a projector that keeps the newest keep payments
// per account (DefaultPaymentCap if keep is not positive). It registers
// casework_payment_events_processed_total on reg, labelled result="stored" for a
// new payment or "duplicate" for a redelivery.
func NewPaymentProjector(pool *pgxpool.Pool, log *slog.Logger, reg prometheus.Registerer, keep int) *PaymentProjector {
	if keep <= 0 {
		keep = DefaultPaymentCap
	}
	p := &PaymentProjector{
		pool: pool, log: log, keep: keep,
		processed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "casework_payment_events_processed_total",
			Help: "Payment events the backoffice consumer has processed and committed, by result.",
		}, []string{"result"}),
	}
	reg.MustRegister(p.processed)
	p.processed.WithLabelValues("stored")
	p.processed.WithLabelValues("duplicate")
	return p
}

// Handle projects one record from payments.events. A non-nil error means the
// record was not processed and its offset must not be committed. Unparseable or
// invalid events return an error wrapping ErrPoison. It is idempotent on
// (tenant, event_id): a redelivered or republished event changes nothing.
func (p *PaymentProjector) Handle(ctx context.Context, rec *kgo.Record) (err error) {
	ctx, span := otel.Tracer("github.com/TheJacobRoberts/casefile/internal/casework").Start(ctx, "backoffice project payment")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()
	var ev paymentsv1.PaymentEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		return fmt.Errorf("%w: unparseable: %w", ErrPoison, err)
	}
	if ev.GetEventId() == "" || ev.GetTenantId() == "" || ev.GetAccountId() == "" || ev.GetIngestedAt() == nil {
		return fmt.Errorf("%w: missing event_id, tenant_id, account_id or ingested_at", ErrPoison)
	}
	ingested := ev.GetIngestedAt().AsTime()
	occurred := ingested
	if ev.GetOccurredAt() != nil {
		occurred = ev.GetOccurredAt().AsTime()
	}
	var device *string
	if d := ev.GetDeviceId(); d != "" {
		device = &d
	}

	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	// One writer per account at a time, so concurrent inserts cannot each trim
	// without seeing the other's row and leave the account over its cap.
	if err := q.LockAccountPayments(ctx, ev.GetTenantId()+"/"+ev.GetAccountId()); err != nil {
		return fmt.Errorf("lock account: %w", err)
	}
	n, err := q.InsertAccountPayment(ctx, sqlc.InsertAccountPaymentParams{
		TenantID: ev.GetTenantId(), EventID: ev.GetEventId(), AccountID: ev.GetAccountId(),
		AmountMinor: ev.GetAmountMinor(), Currency: ev.GetCurrency(), DeviceID: device,
		OccurredAt: pgtype.Timestamptz{Time: occurred, Valid: true},
		IngestedAt: pgtype.Timestamptz{Time: ingested, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("store payment: %w", err)
	}
	if n > 0 {
		if device != nil {
			err = q.UpsertAccountDevice(ctx, sqlc.UpsertAccountDeviceParams{
				TenantID: ev.GetTenantId(), DeviceID: *device, AccountID: ev.GetAccountId(),
				SeenAt: pgtype.Timestamptz{Time: ingested, Valid: true},
			})
			if err != nil {
				return fmt.Errorf("link device: %w", err)
			}
		}
		err = q.TrimAccountPayments(ctx, sqlc.TrimAccountPaymentsParams{
			TenantID: ev.GetTenantId(), AccountID: ev.GetAccountId(), KeepRows: int32(p.keep), //nolint:gosec // small configured cap
		})
		if err != nil {
			return fmt.Errorf("trim payments: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if n > 0 {
		p.processed.WithLabelValues("stored").Inc()
	} else {
		p.processed.WithLabelValues("duplicate").Inc()
		p.log.InfoContext(ctx, "duplicate payment event skipped", "event_id", ev.GetEventId(), "account_id", ev.GetAccountId())
	}
	return nil
}
