// Package casework serves the backoffice HTTP API that analysts use to work
// fraud cases.
package casework

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/identity"
	"github.com/TheJacobRoberts/casefile/internal/platform/metrics"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
	"github.com/TheJacobRoberts/casefile/internal/platform/timeline"
)

const (
	defaultLimit = 100
	maxLimit     = 500
)

var validStatuses = map[string]bool{"open": true, "in_review": true, "closed": true}

// Case is a fraud case as the backoffice API returns it.
type Case struct {
	ID         string    `json:"id"`
	TenantID   string    `json:"tenant_id"`
	AccountID  string    `json:"account_id"`
	Rule       string    `json:"rule"`
	Score      int       `json:"score"`
	Status     string    `json:"status"`
	Resolution *string   `json:"resolution"`
	Assignee   *string   `json:"assignee"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ErrNotFound is returned by a Reader when a case does not exist.
var ErrNotFound = errors.New("case not found")

// ListFilter narrows the queue. Empty fields mean no filter.
type ListFilter struct {
	Status string
	Rule   string
	// Assignee is a user ID; Unassigned selects cases nobody holds. They are
	// alternatives; Unassigned wins if both are set.
	Assignee   string
	Unassigned bool
}

// Reader reads cases. The API depends on this narrow interface, not on the
// Postgres schema.
type Reader interface {
	// List returns cases ordered by score, highest first, then age, oldest first.
	List(ctx context.Context, f ListFilter, limit int) ([]Case, error)
	Get(ctx context.Context, id uuid.UUID) (Case, error)
}

// Authenticator turns a bearer token into the actor making the request. It
// returns identity.ErrUnauthenticated for a token it does not know.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (authz.Actor, error)
}

// ProfileReader looks up a user's display name for GET /v1/me.
type ProfileReader interface {
	DisplayName(ctx context.Context, id string) (string, error)
}

// Errors returned by an Assigner.
var (
	ErrCaseClosed      = errors.New("case is closed")
	ErrUnknownAssignee = errors.New("assignee is not a known user")
)

// DeniedError is returned when the permission check refuses a request. The
// denial has already been audited by the time the caller sees it.
type DeniedError struct{ Reason string }

func (e *DeniedError) Error() string { return "permission denied: " + e.Reason }

// Assigner changes a case's assignee. Implementations run the permission check
// and write the audit entry (the change, or the denial) in one transaction with
// the change.
type Assigner interface {
	Assign(ctx context.Context, actor authz.Actor, id uuid.UUID, assignee string) (Case, error)
}

// DenialRecorder audits a refused request that made no change of its own.
type DenialRecorder interface {
	RecordDenial(ctx context.Context, actor authz.Actor, op authz.Operation, target, reason string) error
}

// PostgresStore implements Reader, Assigner and DenialRecorder over the shared
// Postgres schema.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore returns a store backed by Postgres.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore { return &PostgresStore{pool: pool} }

// List implements Reader.
func (r *PostgresStore) List(ctx context.Context, f ListFilter, limit int) ([]Case, error) {
	p := sqlc.ListCasesParams{TenantID: tenant.NorthwindPay, MaxRows: int32(limit), Unassigned: f.Unassigned} //nolint:gosec // limit is capped by the handler
	if f.Status != "" {
		p.Status = &f.Status
	}
	if f.Rule != "" {
		p.Rule = &f.Rule
	}
	if f.Assignee != "" && !f.Unassigned {
		p.Assignee = &f.Assignee
	}
	rows, err := sqlc.New(r.pool).ListCases(ctx, p)
	if err != nil {
		return nil, err
	}
	out := make([]Case, 0, len(rows))
	for _, row := range rows {
		out = append(out, toCase(row))
	}
	return out, nil
}

// Get implements Reader.
func (r *PostgresStore) Get(ctx context.Context, id uuid.UUID) (Case, error) {
	row, err := sqlc.New(r.pool).GetCase(ctx, sqlc.GetCaseParams{TenantID: tenant.NorthwindPay, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Case{}, ErrNotFound
	}
	if err != nil {
		return Case{}, err
	}
	return toCase(row), nil
}

// RecordDenial implements DenialRecorder.
func (r *PostgresStore) RecordDenial(ctx context.Context, actor authz.Actor, op authz.Operation, target, reason string) error {
	return audit.Write(ctx, r.pool, audit.Denial(actor, op, target, reason, nil))
}

// Assign implements Assigner. The case row is locked for the whole transaction,
// so the check on the current assignee and the update cannot interleave with
// another assignment; the audit entry commits or rolls back with the change.
func (r *PostgresStore) Assign(ctx context.Context, actor authz.Actor, id uuid.UUID, assignee string) (Case, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Case{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)

	row, err := q.GetCaseForUpdate(ctx, sqlc.GetCaseForUpdateParams{TenantID: tenant.NorthwindPay, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Case{}, ErrNotFound
	}
	if err != nil {
		return Case{}, err
	}
	current := ""
	if row.Assignee != nil {
		current = *row.Assignee
	}

	// Assigning to oneself is "assign"; assigning to anyone else is "reassign".
	op := authz.OpReassign
	if assignee == actor.ID {
		op = authz.OpAssign
	}
	target := audit.CaseTarget(id.String())
	if d := authz.Check(actor, op, authz.Target{CaseAssignee: current, NewAssignee: assignee}); !d.Allowed {
		attempted := map[string]any{"assignee": assignee, "current_assignee": nilIfEmpty(current)}
		if err := audit.Write(ctx, tx, audit.Denial(actor, op, target, d.Reason, attempted).ForCase(id, row.AccountID)); err != nil {
			return Case{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return Case{}, err
		}
		return Case{}, &DeniedError{Reason: d.Reason}
	}

	if row.Status == "closed" {
		return Case{}, ErrCaseClosed
	}
	exists, err := identity.NewStore(tx).UserExists(ctx, assignee)
	if err != nil {
		return Case{}, err
	}
	if !exists {
		return Case{}, ErrUnknownAssignee
	}
	if current == assignee {
		return toCase(row), nil // already theirs: nothing changed, nothing to audit
	}

	updated, err := q.AssignCase(ctx, sqlc.AssignCaseParams{TenantID: tenant.NorthwindPay, ID: id, Assignee: &assignee})
	if err != nil {
		return Case{}, err
	}
	action, eventType := audit.ActionCaseAssigned, timeline.TypeAssigned
	if op == authz.OpReassign {
		action, eventType = audit.ActionCaseReassigned, timeline.TypeReassigned
	}
	err = audit.Write(ctx, tx, audit.Entry{
		Actor: actor.ID, ActorKind: actor.Kind, Action: action, Target: target,
		Before: map[string]any{"assignee": nilIfEmpty(current)},
		After:  map[string]any{"assignee": assignee},
	}.ForCase(id, row.AccountID))
	if err != nil {
		return Case{}, err
	}
	if err := timeline.Add(ctx, tx, tenant.NorthwindPay, id, eventType, actor.ID,
		map[string]any{"assignee": assignee, "previous_assignee": nilIfEmpty(current)}); err != nil {
		return Case{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Case{}, err
	}
	return toCase(updated), nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func toCase(row sqlc.Case) Case {
	c := Case{
		ID:         row.ID.String(),
		TenantID:   row.TenantID,
		AccountID:  row.AccountID,
		Rule:       row.Rule,
		Score:      int(row.Score),
		Status:     row.Status,
		CreatedAt:  row.CreatedAt.Time,
		UpdatedAt:  row.UpdatedAt.Time,
		Resolution: row.Resolution,
		Assignee:   row.Assignee,
	}
	return c
}

// Deps are the collaborators of the backoffice handler.
type Deps struct {
	Cases    Reader
	Assigner Assigner
	Timeline TimelineReader
	Accounts AccountReader
	Actions  Actions
	Workflow ActionWorkflow
	Recs     Recommendations
	Auth     Authenticator
	Profiles ProfileReader
	Denials  DenialRecorder
	// Requests audits requests made with an agent credential; nil audits none.
	Requests AgentRequestRecorder
	Log      *slog.Logger
	Registry metrics.Registry
	// MaxPayments is the per-account payment cap the consumer keeps; the account
	// endpoint never returns more. Zero means DefaultPaymentCap.
	MaxPayments int
}

// NewPostgresHandler builds the handler with every collaborator backed by pool.
// The pool should connect as the application role.
func NewPostgresHandler(pool *pgxpool.Pool, log *slog.Logger, reg metrics.Registry) http.Handler {
	return NewPostgresHandlerWithCap(pool, log, reg, DefaultPaymentCap)
}

// NewPostgresHandlerWithCap is NewPostgresHandler for a consumer configured to
// keep maxPayments payments per account.
func NewPostgresHandlerWithCap(pool *pgxpool.Pool, log *slog.Logger, reg metrics.Registry, maxPayments int) http.Handler {
	store := NewPostgresStore(pool)
	// Registered with the handler so every backoffice process exports it.
	reg.MustRegister(NewOpenCasesCollector(pool, log))
	return NewHandler(Deps{Cases: store, Assigner: store, Timeline: store, Accounts: store, Actions: store, Workflow: store, Recs: store, Auth: identity.NewStore(pool), Profiles: identity.NewStore(pool), Denials: store, Requests: store, Log: log, Registry: reg, MaxPayments: maxPayments})
}

type api struct {
	Deps
	metrics *Metrics
}

// NewHandler builds the backoffice HTTP handler and exposes the registry on
// /metrics. Every /v1 route needs "Authorization: Bearer <token>" and runs the
// permission check; healthz and metrics are open.
func NewHandler(d Deps) http.Handler {
	a := &api{Deps: d, metrics: newMetrics(d.Registry)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", a.authenticated("", a.getMe))
	mux.HandleFunc("GET /v1/cases", a.authenticated(authz.OpViewCase, a.listCases))
	mux.HandleFunc("GET /v1/cases/{id}", a.authenticated(authz.OpViewCase, a.getCase))
	mux.HandleFunc("GET /v1/cases/{id}/events", a.authenticated(authz.OpViewCase, a.getTimeline))
	mux.HandleFunc("GET /v1/cases/{id}/account", a.authenticated(authz.OpViewCase, a.getAccount))
	mux.HandleFunc("POST /v1/cases/{id}/comments", a.authenticated("", a.postComment))
	mux.HandleFunc("POST /v1/cases/{id}/close", a.authenticated("", a.postClose))
	mux.HandleFunc("POST /v1/cases/{id}/reopen", a.authenticated("", a.postReopen))
	mux.HandleFunc("GET /v1/cases/{id}/actions", a.authenticated(authz.OpViewCase, a.listCaseActions))
	mux.HandleFunc("POST /v1/cases/{id}/actions", a.authenticated("", a.postAction))
	mux.HandleFunc("GET /v1/cases/{id}/recommendation", a.authenticated(authz.OpViewCase, a.getRecommendation))
	mux.HandleFunc("POST /v1/cases/{id}/recommendation", a.authenticated("", a.postRecommendation))
	mux.HandleFunc("POST /v1/cases/{id}/tool-calls", a.authenticated("", a.postToolCall))
	mux.HandleFunc("POST /v1/cases/{id}/guardrail-events", a.authenticated("", a.postGuardrail))
	mux.HandleFunc("GET /v1/actions", a.authenticated(authz.OpViewCase, a.listActions))
	mux.HandleFunc("POST /v1/actions/{id}/approve", a.authenticated("", a.postApprove))
	mux.HandleFunc("POST /v1/actions/{id}/reject", a.authenticated("", a.postReject))
	mux.HandleFunc("PUT /v1/cases/{id}/assignee", a.authenticated("", a.assignCase))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(d.Registry, promhttp.HandlerOpts{}))
	return mux
}

// authenticated resolves the caller and, when op is set, runs the permission
// check for it, auditing and answering 403 on a deny. Handlers whose operation
// depends on the request body (assign) pass "" and check it themselves.
func (a *api) authenticated(op authz.Operation, next func(http.ResponseWriter, *http.Request, authz.Actor)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			unauthorized(w)
			return
		}
		actor, err := a.Auth.Authenticate(r.Context(), strings.TrimSpace(token))
		if errors.Is(err, identity.ErrUnauthenticated) {
			unauthorized(w)
			return
		}
		if err != nil {
			a.log().ErrorContext(r.Context(), "authenticate", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		serve := func(w http.ResponseWriter) {
			if op != "" {
				target := ""
				if id := r.PathValue("id"); id != "" {
					target = audit.CaseTarget(id)
				}
				if d := authz.Check(actor, op, authz.Target{}); !d.Allowed {
					a.denied(w, r, actor, op, target, d.Reason)
					return
				}
			}
			next(w, r, actor)
		}
		if actor.Kind != authz.KindAgent || a.Requests == nil {
			serve(w)
			return
		}
		// Every request made with an agent credential is audited, whatever the
		// route and the outcome (a refusal included), so a tool call cannot be left
		// unreported and an off-tool read leaves a trace. The response is held
		// until the entry is written: if it cannot be, the agent gets a 500.
		held := newBufferedResponse()
		serve(held)
		if err := a.Requests.RecordAgentRequest(r.Context(), actor, agentRequest(r, held)); err != nil {
			a.log().ErrorContext(r.Context(), "audit agent request", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		held.flush(w)
	}
}

// getMe answers who the bearer token belongs to, so a client can show only the
// controls the role allows. Any authenticated identity may ask about itself.
func (a *api) getMe(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	name := ""
	if a.Profiles != nil {
		var err error
		if name, err = a.Profiles.DisplayName(r.Context(), actor.ID); err != nil {
			a.log().ErrorContext(r.Context(), "load profile", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"id": actor.ID, "display_name": name, "role": string(actor.Role), "kind": string(actor.Kind),
	})
}

func (a *api) log() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// denied audits a refusal and answers 403. If the audit write fails the request
// is a 500: a denial that left no record must not look handled.
func (a *api) denied(w http.ResponseWriter, r *http.Request, actor authz.Actor, op authz.Operation, target, reason string) {
	if err := a.Denials.RecordDenial(r.Context(), actor, op, target, reason); err != nil {
		a.log().ErrorContext(r.Context(), "audit denial", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeError(w, http.StatusForbidden, "permission denied: "+reason)
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="casefile"`)
	writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
}

// listCases returns the case queue: open cases unless ?status= says otherwise,
// filterable by ?rule= and ?assignee= (a user ID, or "unassigned"), highest score
// first and oldest first among equals.
func (a *api) listCases(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	q := r.URL.Query()
	status := "open"
	if q.Has("status") {
		status = q.Get("status")
	}
	if status != "" && !validStatuses[status] {
		writeError(w, http.StatusBadRequest, "status must be open, in_review or closed")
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
	f := ListFilter{Status: status, Rule: q.Get("rule")}
	if as := q.Get("assignee"); as == UnassignedFilter {
		f.Unassigned = true
	} else {
		f.Assignee = as
	}
	cases, err := a.Cases.List(r.Context(), f, limit)
	if err != nil {
		a.log().ErrorContext(r.Context(), "list cases", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cases": cases})
}

// UnassignedFilter is the ?assignee= value that selects cases nobody holds.
const UnassignedFilter = "unassigned"

func (a *api) getCase(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	c, err := a.Cases.Get(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "case not found")
		return
	}
	if err != nil {
		a.log().ErrorContext(r.Context(), "get case", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// assignCase sets the case's assignee: PUT /v1/cases/{id}/assignee with
// {"assignee": "<user id>"}. An actor naming themselves is assigning (analyst and
// up, unless someone else holds the case); naming anyone else is reassigning
// (lead and up). Refusals are 403 and audited.
func (a *api) assignCase(w http.ResponseWriter, r *http.Request, actor authz.Actor) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	var body struct {
		Assignee string `json:"assignee"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Assignee == "" {
		writeError(w, http.StatusBadRequest, `body must be {"assignee": "<user id>"}`)
		return
	}
	c, err := a.Assigner.Assign(r.Context(), actor, id, body.Assignee)
	var denied *DeniedError
	switch {
	case errors.As(err, &denied):
		writeError(w, http.StatusForbidden, denied.Error())
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "case not found")
	case errors.Is(err, ErrCaseClosed):
		writeError(w, http.StatusConflict, "case is closed")
	case errors.Is(err, ErrUnknownAssignee):
		writeError(w, http.StatusUnprocessableEntity, "assignee is not a known user")
	case err != nil:
		a.log().ErrorContext(r.Context(), "assign case", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	default:
		writeJSON(w, http.StatusOK, c)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
