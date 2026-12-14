package scoring

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/payments/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/rules"
)

const tracerName = "github.com/TheJacobRoberts/casefile/internal/scoring"

// RuleHit is one rule that fired for an event: the rule's name and the case
// score, 0 to 100.
type RuleHit struct {
	Rule  string
	Score int
}

// HitResult is what recording one RuleHit did: the case it landed on and whether
// that hit opened the case (true) or was absorbed into one already open (false).
type HitResult struct {
	CaseID string
	Rule   string
	Opened bool
}

// CaseOpener claims a scored source event and, for every rule that fired, writes
// the case, all in one transaction. If the account already has an unclosed case
// for a rule, that hit is absorbed into it. It is idempotent on eventID: a
// redelivered event changes nothing and reports applied == false, whatever the
// hits were the first time and even if a case has since been closed. hits is
// empty when no rule fired; the event is claimed regardless. results has one
// entry per hit, in order, and is nil when applied is false.
//
// A hit that opens a case also writes a case-created event to the transactional
// outbox in the same transaction. A hit absorbed into an open case writes none:
// the case already announced itself, and later changes to it will be their own
// event types.
type CaseOpener interface {
	RecordEvent(ctx context.Context, tenantID, accountID, eventID string, ingestedAt time.Time, hits []RuleHit) (applied bool, results []HitResult, err error)
}

// ErrPoison marks an event that can never be scored: it does not parse or it
// fails validation. Handle returns it wrapped with the reason. The consumer
// does not retry it: it satisfies kafka.ErrPoison, so the consumer moves the
// record to payments.events.dlq and commits its offset (it is never dropped).
var ErrPoison = kafka.Poison("poison payment event")

// Processor scores payment events against every rule.
type Processor struct {
	Rules    rules.Set
	Velocity Velocity
	Cases    CaseOpener
	Log      *slog.Logger
	// Metrics is optional; nil records nothing.
	Metrics *Metrics
}

// Handle scores one record from payments.events. A non-nil error means the
// record was not processed and its offset must not be committed. Unparseable or
// invalid events return an error wrapping ErrPoison.
//
// Every valid event is scored against every rule and claimed exactly once, in
// one transaction with the case writes of all rules that fired. The Redis
// updates come first and are idempotent per event, so a redelivery recomputes
// them harmlessly and then loses the claim, which skips every rule decision.
func (p *Processor) Handle(ctx context.Context, rec *kgo.Record) error {
	start := time.Now()
	applied, hits, results, err := p.handle(ctx, rec)
	p.Metrics.observe(start, err, applied, hits, results)
	return err
}

func (p *Processor) handle(ctx context.Context, rec *kgo.Record) (applied bool, hits []RuleHit, results []HitResult, err error) {
	var ev paymentsv1.PaymentEvent
	if err := proto.Unmarshal(rec.Value, &ev); err != nil {
		return false, nil, nil, fmt.Errorf("%w: unparseable: %w", ErrPoison, err)
	}
	if ev.GetEventId() == "" || ev.GetTenantId() == "" || ev.GetAccountId() == "" || ev.GetIngestedAt() == nil {
		return false, nil, nil, fmt.Errorf("%w: missing event_id, tenant_id, account_id or ingested_at", ErrPoison)
	}
	tenantID, accountID, eventID := ev.GetTenantId(), ev.GetAccountId(), ev.GetEventId()
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.String("event_id", eventID), attribute.String("account_id", accountID), attribute.String("tenant_id", tenantID))
	hits, err = p.score(ctx, &ev)
	if err != nil {
		return false, nil, nil, err
	}

	applied, results, err = p.Cases.RecordEvent(ctx, tenantID, accountID, eventID, ev.GetIngestedAt().AsTime(), hits)
	if err != nil {
		return false, nil, nil, fmt.Errorf("record event: %w", err)
	}
	if !applied {
		p.Log.InfoContext(ctx, "duplicate event skipped", "event_id", eventID, "account_id", accountID)
		return false, hits, nil, nil
	}
	for i, h := range hits {
		attrs := []any{"rule", h.Rule, "account_id", accountID, "score", h.Score}
		if i < len(results) {
			attrs = append(attrs, "case_id", results[i].CaseID, "opened", results[i].Opened)
		}
		p.Log.InfoContext(ctx, "case hit recorded", attrs...)
	}
	return true, hits, results, nil
}

// score updates the Redis velocity counters for ev and applies every rule,
// returning the rules that fired. Its span covers the Redis work.
func (p *Processor) score(ctx context.Context, ev *paymentsv1.PaymentEvent) (hits []RuleHit, err error) {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "scorer score (redis velocity)")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.SetAttributes(attribute.Int("rule_hits", len(hits)))
		span.End()
	}()
	tenantID, accountID, eventID := ev.GetTenantId(), ev.GetAccountId(), ev.GetEventId()
	// Window on ingested_at, set by ingest; occurred_at is client-supplied and unvalidated.
	// Resolve the event's first-seen time before any Redis write, so a copy
	// republished with a later ingested_at writes exactly what the first did and
	// cannot inflate counts for the genuine events after it.
	at, err := p.Velocity.FirstSeen(ctx, tenantID, eventID, ev.GetIngestedAt().AsTime())
	if err != nil {
		return nil, err
	}

	if ct := p.Rules.CardTesting; ct.Enabled() && ct.IsSmall(ev.GetAmountMinor()) {
		count, err := p.Velocity.RecordSmall(ctx, tenantID, accountID, eventID, at, ct.Window)
		if err != nil {
			return nil, err
		}
		if score, fires := ct.Score(count); fires {
			hits = append(hits, RuleHit{rules.CardTestingName, score})
		}
	}
	// A payment without a device_id says nothing about devices and is not counted.
	if ds := p.Rules.DeviceSharing; ds.Enabled() && ev.GetDeviceId() != "" {
		distinct, err := p.Velocity.RecordDevice(ctx, tenantID, accountID, ev.GetDeviceId(), at, ds.Window)
		if err != nil {
			return nil, err
		}
		if score, fires := ds.Score(distinct); fires {
			hits = append(hits, RuleHit{rules.DeviceSharingName, score})
		}
	}
	if vb := p.Rules.VelocityBurst; vb.Enabled() {
		short, baseline, err := p.Velocity.RecordAny(ctx, tenantID, accountID, eventID, at, vb.ShortWindow, vb.BaselineWindow)
		if err != nil {
			return nil, err
		}
		if score, fires := vb.Score(short, baseline); fires {
			hits = append(hits, RuleHit{rules.VelocityBurstName, score})
		}
	}
	return hits, nil
}
