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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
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

// Reader reads cases. The API depends on this narrow interface, not on the
// Postgres schema.
type Reader interface {
	// List returns cases ordered by score, highest first, then age, oldest
	// first. Empty status or rule means no filter.
	List(ctx context.Context, status, rule string, limit int) ([]Case, error)
	Get(ctx context.Context, id uuid.UUID) (Case, error)
}

// PostgresReader reads cases from the shared Postgres schema.
type PostgresReader struct {
	pool *pgxpool.Pool
}

// NewPostgresReader returns a Reader backed by Postgres.
func NewPostgresReader(pool *pgxpool.Pool) *PostgresReader { return &PostgresReader{pool: pool} }

// List implements Reader.
func (r *PostgresReader) List(ctx context.Context, status, rule string, limit int) ([]Case, error) {
	p := sqlc.ListCasesParams{TenantID: tenant.NorthwindPay, MaxRows: int32(limit)} //nolint:gosec // limit is capped by the handler
	if status != "" {
		p.Status = &status
	}
	if rule != "" {
		p.Rule = &rule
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
func (r *PostgresReader) Get(ctx context.Context, id uuid.UUID) (Case, error) {
	row, err := sqlc.New(r.pool).GetCase(ctx, sqlc.GetCaseParams{TenantID: tenant.NorthwindPay, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return Case{}, ErrNotFound
	}
	if err != nil {
		return Case{}, err
	}
	return toCase(row), nil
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

type api struct {
	cases Reader
	log   *slog.Logger
}

// NewHandler builds the backoffice HTTP handler and exposes reg on /metrics.
func NewHandler(cases Reader, log *slog.Logger, reg *prometheus.Registry) http.Handler {
	a := &api{cases: cases, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/cases", a.listCases)
	mux.HandleFunc("GET /v1/cases/{id}", a.getCase)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}

// listCases returns the case queue: open cases unless ?status= says otherwise,
// filterable by ?rule=, highest score first and oldest first among equals.
func (a *api) listCases(w http.ResponseWriter, r *http.Request) {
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
	cases, err := a.cases.List(r.Context(), status, q.Get("rule"), limit)
	if err != nil {
		a.log.Error("list cases", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cases": cases})
}

func (a *api) getCase(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "id must be a UUID")
		return
	}
	c, err := a.cases.Get(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "case not found")
		return
	}
	if err != nil {
		a.log.Error("get case", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
