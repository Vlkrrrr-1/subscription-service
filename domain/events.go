package domain

import "time"

// Event is a domain event recorded by the aggregate itself when state
// changes. Events are pulled by the use case (PullEvents) and persisted
// into the transactional outbox in the same transaction as the state
// change — never dispatched synchronously from inside the domain.
type Event interface {
	// EventName is a stable identifier used for outbox routing.
	EventName() string
	// AggregateID is the id of the subscription the event belongs to.
	AggregateID() string
	// OccurredAt is when the event happened (injected clock, UTC).
	OccurredAt() time.Time
}

// SubscriptionCreatedEvent is recorded when a subscription is created.
type SubscriptionCreatedEvent struct {
	SubscriptionID string
	CustomerID     string
	PlanID         string
	PriceCents     Money
	At             time.Time
}

func (e SubscriptionCreatedEvent) EventName() string     { return "subscription.created" }
func (e SubscriptionCreatedEvent) AggregateID() string   { return e.SubscriptionID }
func (e SubscriptionCreatedEvent) OccurredAt() time.Time { return e.At }

// SubscriptionCancelledEvent is recorded when a subscription is
// cancelled.
//
// RefundCents is fixed at cancellation time. Downstream refund delivery
// (the outbox consumer) must reuse this amount on every retry — never
// recompute it, otherwise each retry would produce a different sum.
type SubscriptionCancelledEvent struct {
	SubscriptionID string
	CustomerID     string
	RefundCents    Money
	At             time.Time
}

func (e SubscriptionCancelledEvent) EventName() string     { return "subscription.cancelled" }
func (e SubscriptionCancelledEvent) AggregateID() string   { return e.SubscriptionID }
func (e SubscriptionCancelledEvent) OccurredAt() time.Time { return e.At }

// Compile-time checks: both event types satisfy Event.
var (
	_ Event = SubscriptionCreatedEvent{}
	_ Event = SubscriptionCancelledEvent{}
)
