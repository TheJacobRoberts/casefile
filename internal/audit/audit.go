// Package audit is the query side of the audit log: the bounded context an
// auditor uses to answer questions about a decision.
//
// Placement. The write side is internal/platform/audit (one function that a
// context calls with its own open transaction, so a change and its entry commit
// together). This package only reads, and it imports nothing from casework,
// scoring or ingest: it reads the shared audit_log table through the shared sqlc
// queries and authenticates through platform identity. cmd/backoffice mounts its
// handler next to casework's, so one process and one port serve both, as in the
// spec's component list.
//
// Ordering guarantee. Entries are returned in (at, id) order, oldest first. at
// is the wall clock at insert (clock_timestamp()), so rows of one transaction
// differ unless they land in the same microsecond, and id breaks any tie. The
// pagination cursor is a keyset on (at, id): pages never repeat or skip a row
// that was committed before the first page was read, whatever rows share a time.
// Not guaranteed: a row whose transaction commits after a reader has already
// paged past its (at, id) is not shown to that reader (id and at are assigned at
// insert, not at commit). Re-run the query to see it.
package audit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	platformaudit "github.com/TheJacobRoberts/casefile/internal/platform/audit"
	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/identity"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

// Page sizes.
const (
	DefaultLimit = 100
	MaxLimit     = 500
)

// Target recorded for a refused query.
const queryTarget = "audit:log"

// Entry is one audit record as the API returns it.
type Entry struct {
	ID        int64           `json:"id"`
	Actor     string          `json:"actor"`
	ActorKind string          `json:"actor_kind"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Before    json.RawMessage `json:"before"`
	After     json.RawMessage `json:"after"`
	At        time.Time       `json:"at"`
	CaseID    *string         `json:"case_id"`
	AccountID *string         `json:"account_id"`
}

// Filter narrows a query. Zero fields mean no filter. From is inclusive and To
// exclusive.
type Filter struct {
	CaseID    uuid.UUID
	AccountID string
	Actor     string
	From, To  time.Time
}

// Page is one page of results. Next is empty on the last page.
type Page struct {
	Entries []Entry `json:"entries"`
	Next    string  `json:"next_cursor"`
}

// ErrBadCursor is returned for a cursor this package did not issue.
var ErrBadCursor = errors.New("invalid cursor")

// Store reads the audit log.
type Store struct{ pool *pgxpool.Pool }

// NewStore returns a Store over pool, which should connect as the app role.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Query returns up to limit entries matching f after cursor (empty for the first
// page). The cursor encodes the (at, id) of the last row of the previous page.
func (s *Store) Query(ctx context.Context, f Filter, cursor string, limit int) (Page, error) {
	// The handler validates limit, but the store must not panic on a bad one.
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	p := sqlc.QueryAuditLogParams{TenantID: tenant.NorthwindPay, MaxRows: int32(limit) + 1} //nolint:gosec // limit is capped by the handler
	if f.CaseID != uuid.Nil {
		p.CaseID = uuid.NullUUID{UUID: f.CaseID, Valid: true}
	}
	if f.AccountID != "" {
		p.AccountID = &f.AccountID
	}
	if f.Actor != "" {
		p.Actor = &f.Actor
	}
	if !f.From.IsZero() {
		p.FromAt = pgtype.Timestamptz{Time: f.From, Valid: true}
	}
	if !f.To.IsZero() {
		p.ToAt = pgtype.Timestamptz{Time: f.To, Valid: true}
	}
	if cursor != "" {
		at, id, err := decodeCursor(cursor)
		if err != nil {
			return Page{}, err
		}
		p.AfterAt = pgtype.Timestamptz{Time: at, Valid: true}
		p.AfterID = &id
	}
	rows, err := sqlc.New(s.pool).QueryAuditLog(ctx, p)
	if err != nil {
		return Page{}, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	page := Page{Entries: make([]Entry, 0, len(rows))}
	for _, r := range rows {
		e := Entry{
			ID: r.ID, Actor: r.Actor, ActorKind: r.ActorKind, Action: r.Action, Target: r.Target,
			Before: r.Before, After: r.After, At: r.At.Time.UTC(), AccountID: r.AccountID,
		}
		if r.CaseID.Valid {
			c := r.CaseID.UUID.String()
			e.CaseID = &c
		}
		page.Entries = append(page.Entries, e)
	}
	if more {
		last := rows[len(rows)-1]
		page.Next = encodeCursor(last.At.Time, last.ID)
	}
	return page, nil
}

// The cursor is opaque to clients: base64url of "<unix microseconds>.<id>".
// Microseconds are Postgres's own resolution, so the round trip is exact.
func encodeCursor(at time.Time, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d.%d", at.UnixMicro(), id)))
}

func decodeCursor(c string) (time.Time, int64, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, 0, ErrBadCursor
	}
	us, id, ok := strings.Cut(string(raw), ".")
	if !ok {
		return time.Time{}, 0, ErrBadCursor
	}
	micros, err1 := strconv.ParseInt(us, 10, 64)
	n, err2 := strconv.ParseInt(id, 10, 64)
	if err1 != nil || err2 != nil {
		return time.Time{}, 0, ErrBadCursor
	}
	return time.UnixMicro(micros), n, nil
}

// Querier is what the handler needs from the store.
type Querier interface {
	Query(ctx context.Context, f Filter, cursor string, limit int) (Page, error)
}

// Authenticator turns a bearer token into the caller. It returns
// identity.ErrUnauthenticated for an unknown token.
type Authenticator interface {
	Authenticate(ctx context.Context, token string) (authz.Actor, error)
}

// Deps are the handler's collaborators. Denials is where a refused query is
// recorded; it is the audit log itself.
type Deps struct {
	Log    Querier
	Auth   Authenticator
	Denial func(ctx context.Context, e platformaudit.Entry) error
	Logger *slog.Logger
}

// NewPostgresHandler builds the handler over pool (app role).
func NewPostgresHandler(pool *pgxpool.Pool, log *slog.Logger) http.Handler {
	return NewHandler(Deps{
		Log:  NewStore(pool),
		Auth: identity.NewStore(pool),
		Denial: func(ctx context.Context, e platformaudit.Entry) error {
			return platformaudit.Write(ctx, pool, e)
		},
		Logger: log,
	})
}

// NewHandler serves GET /v1/audit/log:
//
//	?case_id=<uuid>&account_id=&actor=&from=<RFC3339>&to=<RFC3339>&limit=&cursor=
//
// Filters combine with AND. from is inclusive and to exclusive. limit defaults
// to 100 and is clamped to 500; cursor is the next_cursor of the previous page
// and must be used with the same filters. 401 without a valid token, 403 (itself
// audited) without read_audit, 400 for a malformed parameter.
func NewHandler(d Deps) http.Handler {
	h := &handler{d}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/audit/log", h.query)
	return mux
}

type handler struct{ Deps }

func (h *handler) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

func (h *handler) query(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		unauthorized(w)
		return
	}
	actor, err := h.Auth.Authenticate(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, identity.ErrUnauthenticated) {
		unauthorized(w)
		return
	}
	if err != nil {
		h.logger().ErrorContext(r.Context(), "authenticate", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The check comes before the parameters are looked at, so a denied caller
	// learns nothing, and the denial records what they asked for.
	if d := authz.Check(actor, authz.OpReadAudit, authz.Target{}); !d.Allowed {
		attempted := map[string]any{"query": r.URL.RawQuery}
		if err := h.Denial(r.Context(), platformaudit.Denial(actor, authz.OpReadAudit, queryTarget, d.Reason, attempted)); err != nil {
			h.logger().ErrorContext(r.Context(), "audit denial", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeError(w, http.StatusForbidden, "permission denied: "+d.Reason)
		return
	}

	q := r.URL.Query()
	f := Filter{AccountID: q.Get("account_id"), Actor: q.Get("actor")}
	if v := q.Get("case_id"); v != "" {
		if f.CaseID, err = uuid.Parse(v); err != nil {
			writeError(w, http.StatusBadRequest, "case_id must be a UUID")
			return
		}
	}
	for name, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			if *dst, err = time.Parse(time.RFC3339Nano, v); err != nil {
				writeError(w, http.StatusBadRequest, name+" must be an RFC 3339 time")
				return
			}
		}
	}
	if !f.From.IsZero() && !f.To.IsZero() && !f.From.Before(f.To) {
		writeError(w, http.StatusBadRequest, "from must be before to")
		return
	}
	limit := DefaultLimit
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = min(limit, MaxLimit)
	}
	page, err := h.Log.Query(r.Context(), f, q.Get("cursor"), limit)
	if errors.Is(err, ErrBadCursor) {
		writeError(w, http.StatusBadRequest, "cursor is not valid")
		return
	}
	if err != nil {
		h.logger().ErrorContext(r.Context(), "query audit log", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="casefile"`)
	writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
