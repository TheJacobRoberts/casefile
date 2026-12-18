// Package ingest accepts payment events over HTTP and publishes them to Kafka.
package ingest

import (
	"fmt"
	"strings"
	"time"
)

// supportedCurrencies are the ISO 4217 codes ingest accepts.
var supportedCurrencies = map[string]struct{}{
	"USD": {}, "EUR": {}, "GBP": {},
}

// PaymentRequest is the JSON body of POST /v1/payments.
type PaymentRequest struct {
	AccountID   string     `json:"account_id"`
	AmountMinor int64      `json:"amount_minor"`
	Currency    string     `json:"currency"`
	DeviceID    string     `json:"device_id,omitempty"`
	OccurredAt  *time.Time `json:"occurred_at,omitempty"`
}

// FieldError describes one invalid field.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e FieldError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

// Validate returns one FieldError per invalid field, or nil.
func (r PaymentRequest) Validate() []FieldError {
	var errs []FieldError
	if strings.TrimSpace(r.AccountID) == "" {
		errs = append(errs, FieldError{"account_id", "is required"})
	}
	if r.AmountMinor <= 0 {
		errs = append(errs, FieldError{"amount_minor", "must be greater than zero"})
	}
	if _, ok := supportedCurrencies[r.Currency]; !ok {
		errs = append(errs, FieldError{"currency", "must be one of USD, EUR, GBP"})
	}
	return errs
}
