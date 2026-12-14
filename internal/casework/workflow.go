package casework

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	actionsv1 "github.com/TheJacobRoberts/casefile/gen/northwind/actions/v1"
	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/kafka"
	"github.com/TheJacobRoberts/casefile/internal/platform/outbox"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/timeline"
)

// Action kinds and states. The state machine is requested to approved to
// executed, or requested to rejected. Approving executes in the same transaction,
// so an action is never observed as approved by another transaction.
const (
	KindFreeze   = "freeze"
	KindUnfreeze = "unfreeze"

	StateRequested = "requested"
	StateApproved  = "approved"
	StateRejected  = "rejected"
	StateExecuted  = "executed"

	// MaxReasonLength is the longest decision reason, in characters.
	MaxReasonLength = 1000
)

// Errors returned by ActionWorkflow. All but ErrActionNotFound (404) and the two
// validation errors (422) answer 409: the request is well formed but conflicts
// with the current state.
var (
	ErrActionNotFound      = errors.New("action not found")
	ErrInvalidKind         = errors.New(`kind must be "freeze" or "unfreeze"`)
	ErrInvalidReason       = errors.New("reason is required and at most 1000 characters")
	ErrCaseClosedForAction = errors.New("actions cannot be requested on a closed case")
	ErrAlreadyFrozen       = errors.New("account is already frozen")
	ErrNotFrozen           = errors.New("account is not frozen")
	ErrDuplicatePending    = errors.New("a request of this kind is already pending for the account")
	ErrNotPending          = errors.New("action is not awaiting a decision")
	ErrStaleAction         = errors.New("account status no longer matches this action; reject it")
)

// Action is a freeze or unfreeze request as the API returns it.
type Action struct {
	ID             string     `json:"id"`
	CaseID         string     `json:"case_id"`
	AccountID      string     `json:"account_id"`
	Kind           string     `json:"kind"`
	State          string     `json:"state"`
	RequestedBy    string     `json:"requested_by"`
	DecidedBy      *string    `json:"decided_by"`
	DecisionReason *string    `json:"decision_reason"`
	RequestedAt    time.Time  `json:"requested_at"`
	DecidedAt      *time.Time `json:"decided_at"`
	ExecutedAt     *time.Time `json:"executed_at"`
}

// ActionWorkflow requests and decides actions. Every method that changes
// something locks the case first (ErrNotFound / ErrActionNotFound if absent),
// runs the permission check and audits a denial before any write.
type ActionWorkflow interface {
	Request(ctx context.Context, actor authz.Actor, caseID uuid.UUID, kind string) (Action, error)
	Approve(ctx context.Context, actor authz.Actor, actionID uuid.UUID, reason string) (Action, error)
	Reject(ctx context.Context, actor authz.Actor, actionID uuid.UUID, reason string) (Action, error)
	// ListForCase returns a case's actions oldest first.
	ListForCase(ctx context.Context, caseID uuid.UUID) ([]Action, error)
	// ListByState returns actions oldest first, optionally only those in state.
	ListByState(ctx context.Context, state string, limit int) ([]Action, error)
}

func toAction(a sqlc.Action) Action {
	out := Action{
		ID: a.ID.String(), CaseID: a.CaseID.String(), AccountID: a.AccountID, Kind: a.Kind, State: a.State,
		RequestedBy: a.RequestedBy, DecidedBy: a.DecidedBy, DecisionReason: a.DecisionReason, RequestedAt: a.RequestedAt.Time,
	}
	if a.DecidedAt.Valid {
		out.DecidedAt = &a.DecidedAt.Time
	}
	if a.ExecutedAt.Valid {
		out.ExecutedAt = &a.ExecutedAt.Time
	}
	return out
}

func actionAudit(actor authz.Actor, action string, a sqlc.Action, before, after map[string]any) audit.Entry {
	if after == nil {
		after = map[string]any{}
	}
	after["case_id"] = a.CaseID.String()
	after["account_id"] = a.AccountID
	after["kind"] = a.Kind
	return audit.Entry{Actor: actor.ID, ActorKind: actor.Kind, Action: action, Target: audit.ActionTarget(a.ID.String()), Before: before, After: after, CaseID: a.CaseID, AccountID: a.AccountID}
}

// Request implements ActionWorkflow. A request needs an unclosed case (a closed
// case is finished work; reopen it first), a valid kind, and must make sense for
// the account: no freezing a frozen account, no unfreezing an active one, and no
// second pending request of the same kind for the account (from any case). The
// account row is locked for the checks, and a partial unique index backs them.
func (r *PostgresStore) Request(ctx context.Context, actor authz.Actor, caseID uuid.UUID, kind string) (Action, error) {
	var out Action
	err := r.act(ctx, actor, caseID, authz.OpRequestAction, map[string]any{"kind": kind}, func(tx pgx.Tx, row sqlc.Case) error {
		if kind != KindFreeze && kind != KindUnfreeze {
			return ErrInvalidKind
		}
		if row.Status == "closed" {
			return ErrCaseClosedForAction
		}
		q := sqlc.New(tx)
		status, err := q.LockAccount(ctx, sqlc.LockAccountParams{TenantID: tenant.NorthwindPay, ID: row.AccountID})
		if err != nil {
			return err
		}
		switch {
		case kind == KindFreeze && status == "frozen":
			return ErrAlreadyFrozen
		case kind == KindUnfreeze && status != "frozen":
			return ErrNotFrozen
		}
		pending, err := q.HasPendingAction(ctx, sqlc.HasPendingActionParams{TenantID: tenant.NorthwindPay, AccountID: row.AccountID, Kind: kind})
		if err != nil {
			return err
		}
		if pending {
			return ErrDuplicatePending
		}
		a, err := q.InsertAction(ctx, sqlc.InsertActionParams{
			TenantID: tenant.NorthwindPay, CaseID: caseID, AccountID: row.AccountID, Kind: kind, RequestedBy: actor.ID,
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrDuplicatePending
		}
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, actionAudit(actor, audit.ActionRequested, a, nil,
			map[string]any{"state": StateRequested, "requested_by": actor.ID})); err != nil {
			return err
		}
		out = toAction(a)
		return timeline.Add(ctx, tx, tenant.NorthwindPay, caseID, timeline.TypeActionRequested, actor.ID,
			map[string]any{"action_id": a.ID.String(), "kind": kind})
	})
	return out, err
}

// Approve implements ActionWorkflow: approve and execute in one transaction.
func (r *PostgresStore) Approve(ctx context.Context, actor authz.Actor, id uuid.UUID, reason string) (Action, error) {
	return r.decide(ctx, actor, id, reason, true)
}

// Reject implements ActionWorkflow. A rejection publishes no event.
func (r *PostgresStore) Reject(ctx context.Context, actor authz.Actor, id uuid.UUID, reason string) (Action, error) {
	return r.decide(ctx, actor, id, reason, false)
}

// decide approves (and executes) or rejects a requested action.
//
// Lock order is case, account, action, in that order everywhere, so concurrent
// decisions queue on the case row and the loser then sees a non-pending action
// (409). The account and action rows are locked before the permission check so
// the requester it checks is the committed one, and before the status change and
// outbox.Add so events for one account are written in commit order. The action's
// fixed fields (case, account) are read first without a lock only to find the
// case to lock; the locked re-read is what counts.
func (r *PostgresStore) decide(ctx context.Context, actor authz.Actor, id uuid.UUID, reason string, approve bool) (Action, error) {
	pre, err := sqlc.New(r.pool).GetAction(ctx, sqlc.GetActionParams{TenantID: tenant.NorthwindPay, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Action{}, ErrActionNotFound
	}
	if err != nil {
		return Action{}, err
	}
	op := authz.OpReject
	if approve {
		op = authz.OpApprove
	}

	var locked sqlc.Action
	var accountStatus string
	resolve := func(tx pgx.Tx, row sqlc.Case) (authz.Target, error) {
		q := sqlc.New(tx)
		var err error
		if accountStatus, err = q.LockAccount(ctx, sqlc.LockAccountParams{TenantID: tenant.NorthwindPay, ID: row.AccountID}); err != nil {
			return authz.Target{}, err
		}
		locked, err = q.GetActionForUpdate(ctx, sqlc.GetActionForUpdateParams{TenantID: tenant.NorthwindPay, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return authz.Target{}, ErrActionNotFound
		}
		if err != nil {
			return authz.Target{}, err
		}
		return authz.Target{RequestedBy: locked.RequestedBy}, nil
	}

	var out Action
	err = r.actOn(ctx, actor, pre.CaseID, op, map[string]any{"action_id": id.String(), "reason": reason}, resolve, func(tx pgx.Tx, row sqlc.Case) error {
		reason = strings.TrimSpace(reason)
		if reason == "" || utf8.RuneCountInString(reason) > MaxReasonLength {
			return ErrInvalidReason
		}
		if locked.State != StateRequested {
			return ErrNotPending
		}
		// A freeze approved when the account is already frozen (or an unfreeze
		// when it is active) would change nothing and still publish an event.
		// Request-time checks make this unreachable today; this is the guard if
		// another path ever changes the status while a request waits.
		if approve && ((locked.Kind == KindFreeze && accountStatus == "frozen") || (locked.Kind == KindUnfreeze && accountStatus != "frozen")) {
			return ErrStaleAction
		}
		q := sqlc.New(tx)
		state := StateRejected
		if approve {
			state = StateApproved
		}
		a, err := q.DecideAction(ctx, sqlc.DecideActionParams{
			TenantID: tenant.NorthwindPay, ID: id, State: state, DecidedBy: &actor.ID, DecisionReason: &reason,
		})
		if err != nil {
			return err
		}
		auditAction, timelineType := audit.ActionRejected, timeline.TypeActionRejected
		if approve {
			auditAction, timelineType = audit.ActionApproved, timeline.TypeActionApproved
		}
		if err := audit.Write(ctx, tx, actionAudit(actor, auditAction, a, map[string]any{"state": StateRequested},
			map[string]any{"state": state, "requested_by": a.RequestedBy, "decided_by": actor.ID, "reason": reason})); err != nil {
			return err
		}
		if err := timeline.Add(ctx, tx, tenant.NorthwindPay, row.ID, timelineType, actor.ID,
			map[string]any{"action_id": id.String(), "kind": a.Kind, "reason": reason, "requested_by": a.RequestedBy}); err != nil {
			return err
		}
		if !approve {
			out = toAction(a)
			return nil
		}

		// Execute: the account row is already locked, so change it, then write
		// the outbox row, then commit all of it together.
		a, err = q.ExecuteAction(ctx, sqlc.ExecuteActionParams{TenantID: tenant.NorthwindPay, ID: id})
		if err != nil {
			return err
		}
		newStatus, kind := "frozen", actionsv1.ActionEvent_KIND_FREEZE
		if a.Kind == KindUnfreeze {
			newStatus, kind = "active", actionsv1.ActionEvent_KIND_UNFREEZE
		}
		if err := q.SetAccountStatus(ctx, sqlc.SetAccountStatusParams{TenantID: tenant.NorthwindPay, ID: a.AccountID, Status: newStatus}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, actionAudit(actor, audit.ActionExecuted, a, map[string]any{"state": StateApproved, "account_status": accountStatus},
			map[string]any{"state": StateExecuted, "account_status": newStatus, "approved_by": actor.ID})); err != nil {
			return err
		}
		if err := timeline.Add(ctx, tx, tenant.NorthwindPay, row.ID, timeline.TypeActionExecuted, actor.ID,
			map[string]any{"action_id": id.String(), "kind": a.Kind, "account_status": newStatus}); err != nil {
			return err
		}
		payload, err := proto.Marshal(&actionsv1.ActionEvent{
			Kind: kind, ActionId: a.ID.String(), CaseId: a.CaseID.String(), AccountId: a.AccountID,
			RequestedBy: a.RequestedBy, ApprovedBy: actor.ID, ExecutedAt: timestamppb.New(a.ExecutedAt.Time), TenantId: a.TenantID,
		})
		if err != nil {
			return err
		}
		if _, err := outbox.Add(ctx, tx, outbox.Message{
			TenantID: a.TenantID, Topic: kafka.TopicActionsEvents, Key: a.AccountID, Payload: payload,
		}); err != nil {
			return err
		}
		out = toAction(a)
		return nil
	})
	return out, err
}

// ListForCase implements ActionWorkflow.
func (r *PostgresStore) ListForCase(ctx context.Context, caseID uuid.UUID) ([]Action, error) {
	q := sqlc.New(r.pool)
	if _, err := q.GetCase(ctx, sqlc.GetCaseParams{TenantID: tenant.NorthwindPay, ID: caseID}); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	rows, err := q.ListActionsForCase(ctx, sqlc.ListActionsForCaseParams{TenantID: tenant.NorthwindPay, CaseID: caseID})
	if err != nil {
		return nil, err
	}
	return toActions(rows), nil
}

// ListByState implements ActionWorkflow.
func (r *PostgresStore) ListByState(ctx context.Context, state string, limit int) ([]Action, error) {
	p := sqlc.ListActionsParams{TenantID: tenant.NorthwindPay, MaxRows: int32(limit)} //nolint:gosec // limit is capped by the handler
	if state != "" {
		p.State = &state
	}
	rows, err := sqlc.New(r.pool).ListActions(ctx, p)
	if err != nil {
		return nil, err
	}
	return toActions(rows), nil
}

func toActions(rows []sqlc.Action) []Action {
	out := make([]Action, 0, len(rows))
	for _, a := range rows {
		out = append(out, toAction(a))
	}
	return out
}

// --- HTTP ---

var validActionStates = map[string]bool{StateRequested: true, StateApproved: true, StateRejected: true, StateExecuted: true}

// postAction serves POST /v1/cases/{id}/actions with {"kind": "freeze"|"unfreeze"}:
// 201 and the action. 409 for a closed case, a freeze of a frozen account, an
// unfreeze of an account that is not frozen, or a duplicate pending request.
func (a *api) postAction(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var body struct {
		Kind string `json:"kind"`
	}
	if !decodeBody(w, r, &body, false) {
		writeError(w, http.StatusBadRequest, `body must be {"kind": "freeze" or "unfreeze"}`)
		return
	}
	act, err := a.Workflow.Request(r.Context(), actor, id, body.Kind)
	if err != nil {
		a.writeActionError(r.Context(), w, "request action", err)
		return
	}
	a.metrics.actionRequested(act)
	writeJSON(w, http.StatusCreated, act)
}

func (a *api) postApprove(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	a.decideAction(w, r, actor, true)
}

func (a *api) postReject(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	a.decideAction(w, r, actor, false)
}

// decideAction serves POST /v1/actions/{id}/approve and /reject with
// {"reason": "..."}: 200 and the action (executed, or rejected).
func (a *api) decideAction(w http.ResponseWriter, r *http.Request, actor authz.Actor, approve bool) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !decodeBody(w, r, &body, false) {
		writeError(w, http.StatusBadRequest, `body must be {"reason": "<text>"}`)
		return
	}
	var act Action
	var err error
	if approve {
		act, err = a.Workflow.Approve(r.Context(), actor, id, body.Reason)
	} else {
		act, err = a.Workflow.Reject(r.Context(), actor, id, body.Reason)
	}
	if err != nil {
		a.writeActionError(r.Context(), w, "decide action", err)
		return
	}
	a.metrics.actionDecided(act)
	writeJSON(w, http.StatusOK, act)
}

// listCaseActions serves GET /v1/cases/{id}/actions: the case's actions, oldest first.
func (a *api) listCaseActions(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	acts, err := a.Workflow.ListForCase(r.Context(), id)
	if err != nil {
		a.writeActionError(r.Context(), w, "list case actions", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": acts})
}

// listActions serves GET /v1/actions?state=&limit=: actions across cases, oldest
// first, which with state=requested is a lead's approvals list.
func (a *api) listActions(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	q := r.URL.Query()
	state := q.Get("state")
	if state != "" && !validActionStates[state] {
		writeError(w, http.StatusBadRequest, "state must be requested, approved, rejected or executed")
		return
	}
	limit := defaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			writeError(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(maxLimit))
			return
		}
		limit = n
	}
	acts, err := a.Workflow.ListByState(r.Context(), state, limit)
	if err != nil {
		a.writeActionError(r.Context(), w, "list actions", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": acts})
}
