package domain

import (
	"errors"
	"testing"
	"time"
)

// fixedNow is the deterministic "current time" used across tests. The
// domain never reads the wall clock, so tests fully control time.
var fixedNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func newActive(t *testing.T, price Money, startedAgo time.Duration) *Subscription {
	t.Helper()
	sub, err := NewSubscription("sub-1", "cust-1", "plan-1", price, fixedNow.Add(-startedAgo))
	if err != nil {
		t.Fatalf("NewSubscription: unexpected error: %v", err)
	}
	sub.PullEvents() // drop the creation event; tests below assert cancel events in isolation
	return sub
}

func TestNewSubscription_Invariants(t *testing.T) {
	tests := []struct {
		name     string
		id, cust string
		plan     string
		price    Money
		now      time.Time
		wantErr  error
	}{
		{"empty id", "", "c", "p", 100, fixedNow, ErrInvalidArgument},
		{"empty customer", "s", "", "p", 100, fixedNow, ErrInvalidArgument},
		{"empty plan", "s", "c", "", 100, fixedNow, ErrInvalidArgument},
		{"zero time", "s", "c", "p", 100, time.Time{}, ErrInvalidArgument},
		{"zero price", "s", "c", "p", 0, fixedNow, ErrInvalidPrice},
		{"negative price", "s", "c", "p", -500, fixedNow, ErrInvalidPrice},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewSubscription(tt.id, tt.cust, tt.plan, tt.price, tt.now)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("want %v, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestNewSubscription_StartsActiveAndRecordsEvent(t *testing.T) {
	sub, err := NewSubscription("sub-1", "cust-1", "plan-1", 1200, fixedNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sub.Status() != StatusActive {
		t.Fatalf("want status %s, got %s", StatusActive, sub.Status())
	}

	events := sub.PullEvents()
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	created, ok := events[0].(SubscriptionCreatedEvent)
	if !ok {
		t.Fatalf("want SubscriptionCreatedEvent, got %T", events[0])
	}
	if created.SubscriptionID != "sub-1" || created.CustomerID != "cust-1" ||
		created.PlanID != "plan-1" || created.PriceCents != 1200 || !created.At.Equal(fixedNow) {
		t.Fatalf("event fields mismatch: %+v", created)
	}

	if got := sub.PullEvents(); len(got) != 0 {
		t.Fatalf("PullEvents must clear events, got %d more", len(got))
	}
}

func TestRefundAmount(t *testing.T) {
	const day = 24 * time.Hour

	tests := []struct {
		name  string
		price Money
		used  time.Duration
		want  Money
	}{
		{"day 0: full refund", 3000, 0, 3000},
		{"partial day counts as unused", 3000, 12 * time.Hour, 3000},
		{"first full day used: ceil(1000*29/30)", 1000, 24 * time.Hour, 967},
		{"half period, divisible", 3000, 15 * day, 1500},
		{"non-divisible price keeps cents: 999 * 20/30", 999, 10 * day, 666},
		{"remainder rounds up for customer: 1000 * 23/30", 1000, 7 * day, 767},
		{"last day: ceil(1000/30)", 1000, 29 * day, 34},
		{"period exactly over", 1000, 30 * day, 0},
		{"past period must clamp to 0, never negative", 1000, 45 * day, 0},
		{"clock skew: now before start -> full price", 1000, -2 * day, 1000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sub := newActive(t, tt.price, tt.used)
			if got := sub.refundAmount(fixedNow); got != tt.want {
				t.Fatalf("want %d cents, got %d", tt.want, got)
			}
		})
	}
}

func TestCancel_ZeroTimeRejected(t *testing.T) {
	sub := newActive(t, 3000, 0)

	_, err := sub.Cancel(time.Time{})
	if !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("want ErrInvalidArgument, got %v", err)
	}
	// Invalid input must be a no-op: state unchanged, no events.
	if sub.Status() != StatusActive {
		t.Fatalf("status must stay %s", StatusActive)
	}
	if events := sub.PullEvents(); len(events) != 0 {
		t.Fatalf("no events expected, got %d", len(events))
	}
}

func TestTimeNormalizedToUTC(t *testing.T) {
	// The same instant expressed in a non-UTC zone must behave
	// identically and be stored/emitted in UTC.
	kyiv := time.FixedZone("UTC+3", 3*3600)
	sub, err := NewSubscription("sub-1", "cust-1", "plan-1", 3000, fixedNow.In(kyiv))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if loc := sub.StartDate().Location(); loc != time.UTC {
		t.Fatalf("start date must be UTC, got %v", loc)
	}
	sub.PullEvents()

	refund, err := sub.Cancel(fixedNow.Add(15 * 24 * time.Hour).In(kyiv))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if refund != 1500 {
		t.Fatalf("zone must not change the math: want 1500, got %d", refund)
	}
	cancelled := sub.PullEvents()[0].(SubscriptionCancelledEvent)
	if cancelled.At.Location() != time.UTC {
		t.Fatalf("event time must be UTC, got %v", cancelled.At.Location())
	}
}

func TestCancel_Succeeds(t *testing.T) {
	sub := newActive(t, 3000, 15*24*time.Hour)

	refund, err := sub.Cancel(fixedNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if refund != 1500 {
		t.Fatalf("want refund 1500, got %d", refund)
	}
	if sub.Status() != StatusCancelled {
		t.Fatalf("want status %s, got %s", StatusCancelled, sub.Status())
	}

	events := sub.PullEvents()
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	cancelled, ok := events[0].(SubscriptionCancelledEvent)
	if !ok {
		t.Fatalf("want SubscriptionCancelledEvent, got %T", events[0])
	}
	// The refund in the event is fixed at cancellation time: consumers
	// retry with this exact amount, they never recompute it.
	if cancelled.RefundCents != 1500 || cancelled.SubscriptionID != "sub-1" ||
		cancelled.CustomerID != "cust-1" || !cancelled.At.Equal(fixedNow) {
		t.Fatalf("event fields mismatch: %+v", cancelled)
	}
}

func TestCancel_AlreadyCancelled(t *testing.T) {
	sub := newActive(t, 3000, 0)
	if _, err := sub.Cancel(fixedNow); err != nil {
		t.Fatalf("first cancel: unexpected error: %v", err)
	}
	sub.PullEvents()

	_, err := sub.Cancel(fixedNow)
	if !errors.Is(err, ErrAlreadyCancelled) {
		t.Fatalf("want ErrAlreadyCancelled, got %v", err)
	}
	// The failed cancel must be a no-op: no state change, no new events.
	if sub.Status() != StatusCancelled {
		t.Fatalf("status must stay %s", StatusCancelled)
	}
	if events := sub.PullEvents(); len(events) != 0 {
		t.Fatalf("no events expected on failed cancel, got %d", len(events))
	}
}

func TestReconstitute_DoesNotRecordEvents(t *testing.T) {
	sub, err := Reconstitute("sub-1", "cust-1", "plan-1", 1000, StatusActive, fixedNow, 3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(sub.PullEvents()) != 0 {
		t.Fatal("reconstituted aggregate must not carry events")
	}
	if sub.Version() != 3 {
		t.Fatalf("want version 3, got %d", sub.Version())
	}
}

func TestReconstitute_RejectsCorruptedRows(t *testing.T) {
	tests := []struct {
		name    string
		id      string
		price   Money
		status  Status
		wantErr error
	}{
		{"unknown status", "sub-1", 1000, Status("PAUSED"), ErrInvalidArgument},
		{"empty status", "sub-1", 1000, Status(""), ErrInvalidArgument},
		{"empty id", "", 1000, StatusActive, ErrInvalidArgument},
		{"non-positive price", "sub-1", 0, StatusActive, ErrInvalidPrice},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Reconstitute(tt.id, "c", "p", tt.price, tt.status, fixedNow, 1)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("want %v, got %v", tt.wantErr, err)
			}
		})
	}
}
