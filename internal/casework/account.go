package casework

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/TheJacobRoberts/casefile/internal/platform/authz"
	"github.com/TheJacobRoberts/casefile/internal/platform/db/sqlc"
	"github.com/TheJacobRoberts/casefile/internal/platform/tenant"
)

const (
	defaultPaymentLimit = 50
	maxLinkedAccounts   = 100

	// StatusUnknown is the account status reported when payments exist for an
	// account that has no accounts row yet (the scorer creates the row; this
	// consumer is independent of it and can be ahead).
	StatusUnknown = "unknown"
)

// Payment is one payment in an account's recent history.
type Payment struct {
	EventID     string    `json:"event_id"`
	AmountMinor int64     `json:"amount_minor"`
	Currency    string    `json:"currency"`
	DeviceID    *string   `json:"device_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	IngestedAt  time.Time `json:"ingested_at"`
}

// Device is a device an account has paid from.
type Device struct {
	DeviceID  string    `json:"device_id"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

// LinkedAccount is another account that has paid from at least one of the
// account's devices.
type LinkedAccount struct {
	AccountID     string   `json:"account_id"`
	SharedDevices []string `json:"shared_devices"`
}

// AccountContext is what an analyst sees about a case's account.
type AccountContext struct {
	AccountID      string          `json:"account_id"`
	Status         string          `json:"status"`
	Payments       []Payment       `json:"payments"`
	Devices        []Device        `json:"devices"`
	LinkedAccounts []LinkedAccount `json:"linked_accounts"`
}

// AccountReader reads the account context of a case from the backoffice's own
// read model of payments.events.
type AccountReader interface {
	// AccountContext returns the context of the case's account, with at most
	// paymentLimit payments, newest first. It returns ErrNotFound for an unknown case.
	AccountContext(ctx context.Context, caseID uuid.UUID, paymentLimit int) (AccountContext, error)
}

// AccountContext implements AccountReader.
func (r *PostgresStore) AccountContext(ctx context.Context, caseID uuid.UUID, paymentLimit int) (AccountContext, error) {
	q := sqlc.New(r.pool)
	c, err := q.GetCase(ctx, sqlc.GetCaseParams{TenantID: tenant.NorthwindPay, ID: caseID})
	if errors.Is(err, pgx.ErrNoRows) {
		return AccountContext{}, ErrNotFound
	}
	if err != nil {
		return AccountContext{}, err
	}
	return r.ForAccount(ctx, c.AccountID, paymentLimit)
}

// ForAccount assembles the context for one account, whether or not it has an
// accounts row (status StatusUnknown without one) or a case.
func (r *PostgresStore) ForAccount(ctx context.Context, accountID string, paymentLimit int) (AccountContext, error) {
	q := sqlc.New(r.pool)
	out := AccountContext{AccountID: accountID, Payments: []Payment{}, Devices: []Device{}, LinkedAccounts: []LinkedAccount{}}

	status, err := q.GetAccountStatus(ctx, sqlc.GetAccountStatusParams{TenantID: tenant.NorthwindPay, ID: accountID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		out.Status = StatusUnknown
	case err != nil:
		return AccountContext{}, err
	default:
		out.Status = status
	}

	payments, err := q.ListAccountPayments(ctx, sqlc.ListAccountPaymentsParams{
		TenantID: tenant.NorthwindPay, AccountID: accountID, MaxRows: int32(paymentLimit), //nolint:gosec // limit is capped by the handler
	})
	if err != nil {
		return AccountContext{}, err
	}
	for _, p := range payments {
		out.Payments = append(out.Payments, Payment{
			EventID: p.EventID, AmountMinor: p.AmountMinor, Currency: p.Currency, DeviceID: p.DeviceID,
			OccurredAt: p.OccurredAt.Time, IngestedAt: p.IngestedAt.Time,
		})
	}
	devices, err := q.ListAccountDevices(ctx, sqlc.ListAccountDevicesParams{TenantID: tenant.NorthwindPay, AccountID: accountID})
	if err != nil {
		return AccountContext{}, err
	}
	for _, d := range devices {
		out.Devices = append(out.Devices, Device{DeviceID: d.DeviceID, FirstSeen: d.FirstSeen.Time, LastSeen: d.LastSeen.Time})
	}
	linked, err := q.ListLinkedAccounts(ctx, sqlc.ListLinkedAccountsParams{TenantID: tenant.NorthwindPay, AccountID: accountID, MaxRows: maxLinkedAccounts})
	if err != nil {
		return AccountContext{}, err
	}
	for _, l := range linked {
		out.LinkedAccounts = append(out.LinkedAccounts, LinkedAccount{AccountID: l.AccountID, SharedDevices: l.SharedDevices})
	}
	return out, nil
}

// paymentCap is the most payments an account keeps, and so the most the
// endpoint can return.
func (a *api) paymentCap() int {
	if a.MaxPayments > 0 {
		return a.MaxPayments
	}
	return DefaultPaymentCap
}

// getAccount serves GET /v1/cases/{id}/account: the case account's status,
// recent payments (newest first, ?limit= of them, default 50, clamped to the payment cap),
// devices, and the other accounts sharing any of those devices.
func (a *api) getAccount(w http.ResponseWriter, r *http.Request, _ authz.Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	limit := defaultPaymentLimit
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = n
	}
	limit = min(limit, a.paymentCap()) // no more payments are kept than the cap
	ctxt, err := a.Accounts.AccountContext(r.Context(), id, limit)
	if err != nil {
		a.writeActionError(r.Context(), w, "account context", err)
		return
	}
	writeJSON(w, http.StatusOK, ctxt)
}
