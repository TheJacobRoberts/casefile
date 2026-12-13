package ingest

import (
	"reflect"
	"testing"
)

func TestValidate(t *testing.T) {
	valid := PaymentRequest{AccountID: "acc-1", AmountMinor: 100, Currency: "USD"}
	tests := []struct {
		name   string
		mutate func(*PaymentRequest)
		want   []string
	}{
		{"valid", func(*PaymentRequest) {}, nil},
		{"missing account", func(r *PaymentRequest) { r.AccountID = "" }, []string{"account_id"}},
		{"blank account", func(r *PaymentRequest) { r.AccountID = "  " }, []string{"account_id"}},
		{"zero amount", func(r *PaymentRequest) { r.AmountMinor = 0 }, []string{"amount_minor"}},
		{"negative amount", func(r *PaymentRequest) { r.AmountMinor = -5 }, []string{"amount_minor"}},
		{"unknown currency", func(r *PaymentRequest) { r.Currency = "XXX" }, []string{"currency"}},
		{"lowercase currency", func(r *PaymentRequest) { r.Currency = "usd" }, []string{"currency"}},
		{"missing currency", func(r *PaymentRequest) { r.Currency = "" }, []string{"currency"}},
		{"all bad", func(r *PaymentRequest) { *r = PaymentRequest{} }, []string{"account_id", "amount_minor", "currency"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := valid
			tt.mutate(&r)
			var got []string
			for _, e := range r.Validate() {
				got = append(got, e.Field)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("fields = %v, want %v", got, tt.want)
			}
		})
	}
}
