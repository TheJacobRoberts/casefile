package scoring

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
)

// CaseOpener records a fraud case. If the account already has an unclosed case
// for the rule, the hit is absorbed into it.
type CaseOpener interface {
	OpenCase(ctx context.Context, tenantID, accountID, rule string, score int) error
}

// ErrPoison marks an event that can never be scored: it does not parse or it
// fails validation. Handle returns it wrapped with the reason. The consumer
// retries the record without committing, so a poison event stalls consumption
// until the dead-letter path exists; it is never dropped.
var ErrPoison = errors.New("poison payment event")

// Processor scores payment events.
type Processor struct {
	Rule     CardTesting
	Velocity Velocity
	Cases    CaseOpener
	Log      *slog.Logger
}

// Handle scores one record from payments.events. A non-nil error means the
// record was not processed and its offset must not be committed. Unparseable or
// invalid events return an error wrapping ErrPoison.
func (p *Processor) Handle(ctx context.Context, rec *kgo.Record) error {
	var ev paymentsv1.PaymentEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		return fmt.Errorf("%w: unparseable: %w", ErrPoison, err)
	}
	if ev.GetEventId() == "" || ev.GetTenantId() == "" || ev.GetAccountId() == "" || ev.GetIngestedAt() == nil {
		return fmt.Errorf("%w: missing event_id, tenant_id, account_id or ingested_at", ErrPoison)
	}
	if !p.Rule.IsSmall(ev.GetAmountMinor()) {
		return nil
	}
	// Window on ingested_at, set by ingest; occurred_at is client-supplied and unvalidated.
	count, err := p.Velocity.Record(ctx, ev.GetTenantId(), ev.GetAccountId(), ev.GetEventId(), ev.GetIngestedAt().AsTime(), p.Rule.Window)
	if err != nil {
		return err
	}
	score, fires := p.Rule.Score(count)
	if !fires {
		return nil
	}
	if err := p.Cases.OpenCase(ctx, ev.GetTenantId(), ev.GetAccountId(), CardTestingRule, score); err != nil {
		return fmt.Errorf("open case: %w", err)
	}
	p.Log.Info("card-testing case opened", "account_id", ev.GetAccountId(), "score", score, "count", count)
	return nil
}
