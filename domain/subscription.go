// Package domain holds the subscription aggregate, its domain events
// and its error vocabulary. It imports only the standard library, never
// reads the wall clock (time always arrives as an argument), and knows
// nothing about persistence, HTTP or JSON.
package domain

import (
	"fmt"
	"strings"
	"time"
)

// Status is the lifecycle state of a subscription. A dedicated type
// keeps status values centralized and pushes business code towards the
// named constants instead of scattered string literals.
type Status string

const (
	StatusActive    Status = "ACTIVE"
	StatusCancelled Status = "CANCELLED"
)

func (s Status) valid() bool {
	switch s {
	case StatusActive, StatusCancelled:
		return true
	}
	return false
}

// billingPeriodDays is the length of one billing period.
//
// Simplification: every plan is billed in fixed 30-day periods. In a
// real system the period belongs to the plan (monthly/yearly, calendar
// months of 28–31 days); see REVIEW.md. Kept as a named constant so the
// assumption is explicit and lives in exactly one place.
const billingPeriodDays = 30

// Subscription is the aggregate root of the subscription bounded
// context.
//
// All fields are private and there are no setters: state changes only
// through behaviour methods (Cancel), which guard the aggregate's
// invariants and record domain events (change tracking). The aggregate
// knows nothing about persistence, HTTP or JSON, and never reads the
// wall clock — time always arrives as an argument.
type Subscription struct {
	id         string
	customerID string
	planID     string
	price      Money // cents per billing period
	status     Status
	startDate  time.Time // UTC, start of the current billing period
	version    int64     // optimistic-lock version, managed by persistence

	events []Event // uncommitted domain events, pulled by the use case
}

// NewSubscription creates a new ACTIVE subscription starting at now and
// records SubscriptionCreatedEvent. The constructor enforces invariants:
// a caller cannot create a subscription in an arbitrary status or with a
// non-positive price. now must come from an injected Clock, never from
// time.Now() inside the domain.
func NewSubscription(id, customerID, planID string, price Money, now time.Time) (*Subscription, error) {
	switch {
	case strings.TrimSpace(id) == "":
		return nil, fmt.Errorf("%w: subscription id is empty", ErrInvalidArgument)
	case strings.TrimSpace(customerID) == "":
		return nil, fmt.Errorf("%w: customer id is empty", ErrInvalidArgument)
	case strings.TrimSpace(planID) == "":
		return nil, fmt.Errorf("%w: plan id is empty", ErrInvalidArgument)
	case now.IsZero():
		return nil, fmt.Errorf("%w: start time is zero", ErrInvalidArgument)
	}
	if price <= 0 {
		return nil, fmt.Errorf("%w: got %d", ErrInvalidPrice, price)
	}

	s := &Subscription{
		id:         id,
		customerID: customerID,
		planID:     planID,
		price:      price,
		status:     StatusActive,
		startDate:  now.UTC(),
		version:    1,
	}
	s.record(SubscriptionCreatedEvent{
		SubscriptionID: s.id,
		CustomerID:     s.customerID,
		PlanID:         s.planID,
		PriceCents:     s.price,
		At:             s.startDate,
	})
	return s, nil
}

// Reconstitute rebuilds an aggregate from persisted state. It is meant
// for repository hydration only: it does not re-run business rules and
// does not record events, but it does reject obviously corrupted data —
// a storage row with an unknown status or a non-positive price must fail
// loudly at load time, not surface later as a bogus refund.
func Reconstitute(id, customerID, planID string, price Money, status Status, startDate time.Time, version int64) (*Subscription, error) {
	switch {
	case strings.TrimSpace(id) == "":
		return nil, fmt.Errorf("%w: subscription id is empty", ErrInvalidArgument)
	case !status.valid():
		return nil, fmt.Errorf("%w: unknown status %q", ErrInvalidArgument, status)
	case price <= 0:
		return nil, fmt.Errorf("%w: got %d", ErrInvalidPrice, price)
	}
	return &Subscription{
		id:         id,
		customerID: customerID,
		planID:     planID,
		price:      price,
		status:     status,
		startDate:  startDate.UTC(),
		version:    version,
	}, nil
}

// Cancel transitions the subscription to CANCELLED, computes the refund
// due at now and records SubscriptionCancelledEvent.
//
// The "already cancelled" invariant lives here — inside the aggregate —
// so no caller can bypass it. The refund amount is computed once and
// fixed in the event; delivery retries must reuse it.
func (s *Subscription) Cancel(now time.Time) (Money, error) {
	if now.IsZero() {
		return 0, fmt.Errorf("%w: cancellation time is zero", ErrInvalidArgument)
	}
	if s.status == StatusCancelled {
		return 0, ErrAlreadyCancelled
	}

	refund := s.refundAmount(now)
	s.status = StatusCancelled
	s.record(SubscriptionCancelledEvent{
		SubscriptionID: s.id,
		CustomerID:     s.customerID,
		RefundCents:    refund,
		At:             now.UTC(),
	})
	return refund, nil
}

// refundAmount returns the pro-rata refund due if the subscription is
// cancelled at now. It is deliberately unexported: the authoritative
// amount is the one Cancel fixes into SubscriptionCancelledEvent —
// nothing outside the aggregate may recompute a refund later (a retry
// recomputing "now" would pay a different sum every attempt).
//
// Policy (explicit, because every point below is a business decision):
//   - whole days only; a started but unfinished day counts as unused;
//   - clamped to [0, price]: a subscription past its billing period
//     refunds 0 — it never goes negative (the original code could
//     produce a negative "refund", i.e. charge the customer);
//   - integer math only, multiply before divide (dividing first would
//     truncate and systematically lose cents);
//   - the division remainder rounds up — in the customer's favour.
func (s *Subscription) refundAmount(now time.Time) Money {
	daysUsed := int64(now.UTC().Sub(s.startDate) / (24 * time.Hour))
	if daysUsed < 0 {
		// now before startDate (clock skew): nothing used yet.
		daysUsed = 0
	}

	remaining := int64(billingPeriodDays) - daysUsed
	if remaining <= 0 {
		return 0
	}

	// remaining <= billingPeriodDays here, so the result never exceeds
	// price. Overflow is not a practical concern: price would need to
	// exceed ~3e17 cents for price*remaining to overflow int64.
	numerator := int64(s.price) * remaining
	return Money((numerator + billingPeriodDays - 1) / billingPeriodDays)
}

// PullEvents returns the recorded events and clears the internal list.
// Called once per unit of work when converting aggregate changes into
// outbox mutations.
func (s *Subscription) PullEvents() []Event {
	events := s.events
	s.events = nil
	return events
}

func (s *Subscription) record(e Event) { s.events = append(s.events, e) }

// Read-only accessors used by use cases and persistence. There are
// deliberately no setters.

func (s *Subscription) ID() string           { return s.id }
func (s *Subscription) CustomerID() string   { return s.customerID }
func (s *Subscription) PlanID() string       { return s.planID }
func (s *Subscription) Price() Money         { return s.price }
func (s *Subscription) Status() Status       { return s.status }
func (s *Subscription) StartDate() time.Time { return s.startDate }
func (s *Subscription) Version() int64       { return s.version }
