package contracts

import (
	"context"

	"github.com/Vlkrrrr-1/subscription-service/domain"
)

// RefundRequest instructs the billing provider to refund a customer.
//
// AmountCents is int64 cents end to end — the float64 ↔ cents conversion
// (if the provider's wire format needs it) is the adapter's problem and
// must never leak into use cases or domain.
type RefundRequest struct {
	// IdempotencyKey deduplicates retries on the provider side. A
	// cancellation produces exactly one refund obligation, so the key
	// is derived from the subscription id — retrying a failed delivery
	// can never produce a second refund.
	IdempotencyKey string
	SubscriptionID string
	AmountCents    domain.Money
}

// BillingClient is the port to the external billing provider.
type BillingClient interface {
	// ValidateCustomer reports whether the customer may subscribe.
	//
	// A non-nil error means UNKNOWN — the provider was unreachable or
	// answered abnormally. Callers must treat that as a failure of the
	// operation, never as "customer is invalid": conflating the two
	// either rejects every valid customer while billing is down, or
	// silently lets unverified customers through.
	ValidateCustomer(ctx context.Context, customerID string) (bool, error)

	// Refund asks the provider to pay the amount back. Safe to retry
	// with the same IdempotencyKey.
	Refund(ctx context.Context, req RefundRequest) error
}
