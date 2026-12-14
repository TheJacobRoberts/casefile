package triage

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	casesv1 "github.com/TheJacobRoberts/casefile/gen/northwind/cases/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

// ErrPoison marks a case event that can never be handled: it does not parse, is
// missing its identifiers, or names a case the backoffice does not have. Handle
// returns it wrapped with the reason. It satisfies kafka.ErrPoison, so the
// consumer moves the record to cases.events.dlq and commits it.
var ErrPoison = kafka.Poison("poison case event")

// Handler returns the kafka.Handler for cases.events: a case-created event runs
// the agent on that case; other event types are skipped (and committed).
// Delivery is at least once and the agent is idempotent per case, so a
// redelivered event stores no second recommendation.
func (a *Agent) Handler() kafka.Handler {
	return func(ctx context.Context, rec *kgo.Record) error {
		var ev casesv1.CaseEvent
		if err := proto.Unmarshal(rec.Value, &ev); err != nil {
			return fmt.Errorf("%w: unparseable: %w", ErrPoison, err)
		}
		if _, err := uuid.Parse(ev.GetCaseId()); err != nil {
			return fmt.Errorf("%w: case_id %q is not a UUID", ErrPoison, ev.GetCaseId())
		}
		// The backoffice API is single-tenant (every call is for tenant.NorthwindPay),
		// so an event for another tenant must not be triaged against this one's cases.
		if ev.GetTenantId() != tenant.NorthwindPay {
			return fmt.Errorf("%w: tenant_id %q is not %q", ErrPoison, ev.GetTenantId(), tenant.NorthwindPay)
		}
		if ev.GetType() != casesv1.CaseEvent_TYPE_CASE_CREATED {
			a.Log.DebugContext(ctx, "skipping case event of a type the agent does not handle", "type", ev.GetType().String(), "case_id", ev.GetCaseId())
			a.Metrics.skipped()
			return nil
		}
		out, err := a.Triage(ctx, CaseInfo{CaseID: ev.GetCaseId(), AccountID: ev.GetAccountId(), Rule: ev.GetRule(), Score: int(ev.GetScore())})
		if err != nil {
			if errors.Is(err, ErrUnknownCase) {
				return fmt.Errorf("%w: %w", ErrPoison, err)
			}
			return err
		}
		a.Log.InfoContext(ctx, "case triaged", "case_id", ev.GetCaseId(), "outcome", string(out), "model", a.Model.Name())
		return nil
	}
}
