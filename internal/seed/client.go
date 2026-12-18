// Package seed fills a running stack with synthetic data through the public
// ingest API: accounts, steady background traffic and named attack scenarios.
// It never writes to a database. All identifiers are obviously fake.
package seed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// IdempotencyKeyHeader is the ingest header carrying the idempotency key.
const IdempotencyKeyHeader = "Idempotency-Key"

// Payment is the JSON body of POST /v1/payments.
type Payment struct {
	AccountID   string `json:"account_id"`
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
	DeviceID    string `json:"device_id,omitempty"`
}

// Client sends payments to the ingest HTTP API. Every request carries an
// Idempotency-Key of the form seed-<RunID>-<n>, so a retry after a 503 reuses
// the key and the same payload, as the API contract requires.
type Client struct {
	BaseURL string
	RunID   string
	HTTP    *http.Client

	seq     atomic.Int64
	Retries int           // extra attempts on 503 or a transport error
	Backoff time.Duration // wait before the first retry; doubles each time
}

// NewClient returns a Client for the ingest service at baseURL. runID keeps
// idempotency keys unique between runs.
func NewClient(baseURL, runID string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		RunID:   runID,
		HTTP:    &http.Client{Timeout: 15 * time.Second},
		Retries: 3,
		Backoff: 200 * time.Millisecond,
	}
}

// Send submits one payment under a fresh idempotency key and returns once ingest
// has accepted it (202).
func (c *Client) Send(ctx context.Context, p Payment) error {
	if p.Currency == "" {
		p.Currency = "USD"
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("seed-%s-%d", c.RunID, c.seq.Add(1))
	backoff := c.Backoff
	var lastErr error
	for attempt := 0; attempt <= c.Retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			backoff *= 2
		}
		retry, err := c.post(ctx, key, body)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry {
			return err
		}
	}
	return fmt.Errorf("giving up after %d attempts: %w", c.Retries+1, lastErr)
}

// post makes one attempt. retry reports whether the same key may be retried.
func (c *Client) post(ctx context.Context, key string, body []byte) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/payments", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(IdempotencyKeyHeader, key)
	resp, err := c.HTTP.Do(req) //nolint:gosec // URL is operator-supplied
	if err != nil {
		return ctx.Err() == nil, fmt.Errorf("post payment: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	switch resp.StatusCode {
	case http.StatusAccepted:
		return false, nil
	case http.StatusServiceUnavailable:
		return true, fmt.Errorf("ingest returned 503: %s", bytes.TrimSpace(b))
	default:
		return false, fmt.Errorf("ingest returned %d: %s", resp.StatusCode, bytes.TrimSpace(b))
	}
}
