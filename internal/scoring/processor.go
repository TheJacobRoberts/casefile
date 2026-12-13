package scoring

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
)

// CaseOpener claims a scored source event and, when the rule fired, writes the
// case, in one transaction. If the account already has an unclosed case for the
// rule, the hit is absorbed into it. It is idempotent on eventID: a redelivered
// event changes nothing and reports applied == false, whether or not the rule
// fired the first time and even if the case has since been closed. score is nil
// when the rule did not fire.
type CaseOpener interface {
	RecordEvent(ctx context.Context, tenantID, accountID, rule, eventID string, ingestedAt time.Time, score *int) (applied bool, err error)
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
	var hit *int
	if fires {
		hit = &score
	}
	applied, err := p.Cases.RecordEvent(ctx, ev.GetTenantId(), ev.GetAccountId(), CardTestingRule, ev.GetEventId(), ev.GetIngestedAt().AsTime(), hit)
	if err != nil {
		return fmt.Errorf("record event: %w", err)
	}
	if !applied {
		p.Log.Info("duplicate event skipped", "event_id", ev.GetEventId(), "account_id", ev.GetAccountId())
		return nil
	}
	if fires {
		p.Log.Info("card-testing case hit recorded", "account_id", ev.GetAccountId(), "score", score, "count", count)
	}
	return nil
}
