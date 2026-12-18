package casework

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/timeline"
)

// MaxCommentLength is the longest comment, in characters.
const MaxCommentLength = 4000

// Errors returned by Actions.
var (
	ErrAlreadyClosed     = errors.New("case is already closed")
	ErrNotClosed         = errors.New("case is not closed")
	ErrReopenConflict    = errors.New("another case for the same account and rule is already open")
	ErrInvalidResolution = errors.New(`resolution must be "fraud" or "legitimate"`)
	ErrInvalidComment    = errors.New("comment text is required and at most 4000 characters")
)

// TimelineEvent is one entry on a case's timeline.
type TimelineEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Actor   string          `json:"actor"`
	Payload json.RawMessage `json:"payload"`
	At      time.Time       `json:"at"`
}

// TimelineReader reads a case's timeline.
type TimelineReader interface {
	// Timeline returns the case's entries in order, oldest first.
	Timeline(ctx context.Context, id uuid.UUID) ([]TimelineEvent, error)
}

// Actions are the case-working changes. Every implementation locks the case
// (ErrNotFound if it does not exist), runs the permission check and, on a deny,
// audits it and returns *DeniedError, all before any write. A change, its audit
// entry and its timeline entry commit in one transaction.
type Actions interface {
	Comment(ctx context.Context, actor authz.Actor, id uuid.UUID, text string) (TimelineEvent, error)
	Close(ctx context.Context, actor authz.Actor, id uuid.UUID, resolution string) (Case, error)
	Reopen(ctx context.Context, actor authz.Actor, id uuid.UUID, reason string) (Case, error)
}

// Timeline implements TimelineReader.
func (r *PostgresStore) Timeline(ctx context.Context, id uuid.UUID) ([]TimelineEvent, error) {
	q := sqlc.New(r.pool)
	if _, err := q.GetCase(ctx, sqlc.GetCaseParams{TenantID: tenant.NorthwindPay, ID: id}); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	rows, err := q.ListCaseEvents(ctx, sqlc.ListCaseEventsParams{TenantID: tenant.NorthwindPay, CaseID: id})
	if err != nil {
		return nil, err
	}
	out := make([]TimelineEvent, 0, len(rows))
	for _, e := range rows {
		out = append(out, toTimelineEvent(e))
	}
	return out, nil
}

func toTimelineEvent(e sqlc.CaseEvent) TimelineEvent {
	return TimelineEvent{ID: e.ID, Type: e.Type, Actor: e.Actor, Payload: e.Payload, At: e.At.Time}
}

// act runs one case action in a transaction: lock the case, 404 if absent,
// permission check (a deny is audited and committed, with nothing else written),
// then fn makes the change. fn's error rolls everything back.
func (r *PostgresStore) act(ctx context.Context, actor authz.Actor, id uuid.UUID, op authz.Operation, attempted map[string]any,
	fn func(tx pgx.Tx, row sqlc.Case) error) error {
	return r.actOn(ctx, actor, id, op, attempted, nil, fn)
}

// actOn is act with a hook that runs after the case is locked and before the
// permission check, to lock further rows and build the authz target from them
// (an approval needs the action's requester). It may only read and lock: the
// check still precedes every write. A nil resolve uses the case's assignee.
func (r *PostgresStore) actOn(ctx context.Context, actor authz.Actor, id uuid.UUID, op authz.Operation, attempted map[string]any,
	resolve func(tx pgx.Tx, row sqlc.Case) (authz.Target, error), fn func(tx pgx.Tx, row sqlc.Case) error) error {
	return r.actLocked(ctx, false, actor, id, op, attempted, resolve, fn)
}

// actLocked is actOn with a choice of lock on the case row: FOR UPDATE, or with
// light FOR KEY SHARE, for an action that writes only an audit entry and so
// needs the case to exist but not to be held against other writers.
func (r *PostgresStore) actLocked(ctx context.Context, light bool, actor authz.Actor, id uuid.UUID, op authz.Operation, attempted map[string]any,
	resolve func(tx pgx.Tx, row sqlc.Case) (authz.Target, error), fn func(tx pgx.Tx, row sqlc.Case) error) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var row sqlc.Case
	if light {
		row, err = sqlc.New(tx).GetCaseForKeyShare(ctx, sqlc.GetCaseForKeyShareParams{TenantID: tenant.NorthwindPay, ID: id})
	} else {
		row, err = sqlc.New(tx).GetCaseForUpdate(ctx, sqlc.GetCaseForUpdateParams{TenantID: tenant.NorthwindPay, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	current := ""
	if row.Assignee != nil {
		current = *row.Assignee
	}
	target := authz.Target{CaseAssignee: current}
	if resolve != nil {
		if target, err = resolve(tx, row); err != nil {
			return err
		}
		target.CaseAssignee = current
	}
	if d := authz.Check(actor, op, target); !d.Allowed {
		if err := audit.Write(ctx, tx, audit.Denial(actor, op, audit.CaseTarget(id.String()), d.Reason, attempted).ForCase(id, row.AccountID)); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return &DeniedError{Reason: d.Reason}
	}
	if err := fn(tx, row); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Comment implements Actions. A closed case can still be commented on.
func (r *PostgresStore) Comment(ctx context.Context, actor authz.Actor, id uuid.UUID, text string) (TimelineEvent, error) {
	var ev TimelineEvent
	err := r.act(ctx, actor, id, authz.OpComment, map[string]any{"action": "comment"}, func(tx pgx.Tx, row sqlc.Case) error {
		text = strings.TrimSpace(text)
		if text == "" || utf8.RuneCountInString(text) > MaxCommentLength {
			return ErrInvalidComment
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionCaseCommented,
			Target: audit.CaseTarget(id.String()), After: map[string]any{"text": text},
		}.ForCase(id, row.AccountID)); err != nil {
			return err
		}
		if err := timeline.Add(ctx, tx, tenant.NorthwindPay, id, timeline.TypeCommented, actor.ID, map[string]any{"text": text}); err != nil {
			return err
		}
		e, err := lastEvent(ctx, tx, id)
		ev = e
		return err
	})
	return ev, err
}

// Close implements Actions: open or in_review to closed, with a resolution.
func (r *PostgresStore) Close(ctx context.Context, actor authz.Actor, id uuid.UUID, resolution string) (Case, error) {
	var out Case
	err := r.act(ctx, actor, id, authz.OpClose, map[string]any{"resolution": resolution}, func(tx pgx.Tx, row sqlc.Case) error {
		if row.Status == "closed" {
			return ErrAlreadyClosed
		}
		if resolution != "fraud" && resolution != "legitimate" {
			return ErrInvalidResolution
		}
		updated, err := sqlc.New(tx).CloseCase(ctx, sqlc.CloseCaseParams{TenantID: tenant.NorthwindPay, ID: id, Resolution: &resolution})
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionCaseClosed, Target: audit.CaseTarget(id.String()),
			Before: map[string]any{"status": row.Status, "resolution": nil},
			After:  map[string]any{"status": "closed", "resolution": resolution},
		}.ForCase(id, row.AccountID)); err != nil {
			return err
		}
		out = toCase(updated)
		return timeline.Add(ctx, tx, tenant.NorthwindPay, id, timeline.TypeClosed, actor.ID,
			map[string]any{"resolution": resolution, "previous_status": row.Status})
	})
	return out, err
}

// Reopen implements Actions: closed to open, clearing the resolution (kept in
// the audit entry and on the timeline). It is refused when a newer case for the
// same account and rule is unclosed, because only one may be.
func (r *PostgresStore) Reopen(ctx context.Context, actor authz.Actor, id uuid.UUID, reason string) (Case, error) {
	var out Case
	err := r.act(ctx, actor, id, authz.OpReopen, map[string]any{"action": "reopen"}, func(tx pgx.Tx, row sqlc.Case) error {
		if row.Status != "closed" {
			return ErrNotClosed
		}
		updated, err := sqlc.New(tx).ReopenCase(ctx, sqlc.ReopenCaseParams{TenantID: tenant.NorthwindPay, ID: id})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrReopenConflict
		}
		if err != nil {
			return err
		}
		payload := map[string]any{"previous_resolution": row.Resolution}
		after := map[string]any{"status": "open", "resolution": nil}
		if reason = strings.TrimSpace(reason); reason != "" {
			payload["reason"] = reason
			after["reason"] = reason
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			Actor: actor.ID, ActorKind: actor.Kind, Action: audit.ActionCaseReopened, Target: audit.CaseTarget(id.String()),
			Before: map[string]any{"status": "closed", "resolution": row.Resolution}, After: after,
		}.ForCase(id, row.AccountID)); err != nil {
			return err
		}
		out = toCase(updated)
		return timeline.Add(ctx, tx, tenant.NorthwindPay, id, timeline.TypeReopened, actor.ID, payload)
	})
	return out, err
}

func lastEvent(ctx context.Context, tx pgx.Tx, id uuid.UUID) (TimelineEvent, error) {
	rows, err := sqlc.New(tx).ListCaseEvents(ctx, sqlc.ListCaseEventsParams{TenantID: tenant.NorthwindPay, CaseID: id})
	if err != nil || len(rows) == 0 {
		return TimelineEvent{}, err
	}
	return toTimelineEvent(rows[len(rows)-1]), nil
}

// --- HTTP ---

func parseID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return uuid.Nil, false
	}
	return id, true
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any, allowEmpty bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && (!allowEmpty || !errors.Is(err, io.EOF)) {
		return false
	}
	return true
}

// writeActionError maps the errors every action can return.
func (a *api) writeActionError(ctx context.Context, w http.ResponseWriter, what string, err error) {
	var denied *DeniedError
	switch {
	case errors.As(err, &denied):
		writeError(w, http.StatusForbidden, denied.Error())
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "case not found")
	case errors.Is(err, ErrActionNotFound):
		writeError(w, http.StatusNotFound, "action not found")
	case errors.Is(err, ErrAlreadyClosed), errors.Is(err, ErrNotClosed), errors.Is(err, ErrReopenConflict),
		errors.Is(err, ErrCaseClosedForAction), errors.Is(err, ErrAlreadyFrozen), errors.Is(err, ErrNotFrozen),
		errors.Is(err, ErrDuplicatePending), errors.Is(err, ErrNotPending), errors.Is(err, ErrStaleAction):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrInvalidResolution), errors.Is(err, ErrInvalidComment),
		errors.Is(err, ErrInvalidKind), errors.Is(err, ErrInvalidReason):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		a.log().ErrorContext(ctx, what, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// getTimeline serves GET /v1/cases/{id}/events: the timeline, oldest first.
func (a *api) getTimeline(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	events, err := a.Timeline.Timeline(r.Context(), id)
	if err != nil {
		a.writeActionError(r.Context(), w, "timeline", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// postComment serves POST /v1/cases/{id}/comments with {"text": "..."}: 201 and the entry.
func (a *api) postComment(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if !decodeBody(w, r, &body, false) {
		writeError(w, http.StatusBadRequest, `body must be {"text": "<comment>"}`)
		return
	}
	ev, err := a.Actions.Comment(r.Context(), actor, id, body.Text)
	if err != nil {
		a.writeActionError(r.Context(), w, "comment", err)
		return
	}
	writeJSON(w, http.StatusCreated, ev)
}

// postClose serves POST /v1/cases/{id}/close with {"resolution": "fraud"|"legitimate"}.
func (a *api) postClose(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var body struct {
		Resolution string `json:"resolution"`
	}
	if !decodeBody(w, r, &body, true) {
		writeError(w, http.StatusBadRequest, `body must be {"resolution": "fraud" or "legitimate"}`)
		return
	}
	c, err := a.Actions.Close(r.Context(), actor, id, body.Resolution)
	if err != nil {
		a.writeActionError(r.Context(), w, "close case", err)
		return
	}
	a.metrics.caseClosed(c)
	writeJSON(w, http.StatusOK, c)
}

// postReopen serves POST /v1/cases/{id}/reopen with an optional {"reason": "..."}.
func (a *api) postReopen(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if !decodeBody(w, r, &body, true) {
		writeError(w, http.StatusBadRequest, `body must be empty or {"reason": "<text>"}`)
		return
	}
	c, err := a.Actions.Reopen(r.Context(), actor, id, body.Reason)
	if err != nil {
		a.writeActionError(r.Context(), w, "reopen case", err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}
