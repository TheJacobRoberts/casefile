// Package tenant holds the tenant identity carried on every record.
package tenant

// NorthwindPay is the only tenant. Every table and event still carries it so
// multi-tenancy stays open later.
const NorthwindPay = "northwind-pay"
