package repo

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
	"github.com/Vlkrrrr-1/subscription-service/domain"
)

// The mutations are plain functions over contracts.Executor, so they are
// testable with a fake executor — no database and no sqlmock. GetByID
// and the Committer run against the stdlib stub driver (see
// stub_driver_test.go / committer_test.go).

var fixedNow = time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC)

type execCall struct {
	query string
	args  []any
}

type fakeExecutor struct {
	calls    []execCall
	affected int64
	err      error
}

func (e *fakeExecutor) ExecContext(_ context.Context, query string, args ...any) (contracts.Result, error) {
	e.calls = append(e.calls, execCall{query: query, args: args})
	if e.err != nil {
		return nil, e.err
	}
	return fakeResult{affected: e.affected}, nil
}

type fakeResult struct{ affected int64 }

func (r fakeResult) RowsAffected() (int64, error) { return r.affected, nil }

func activeSub(t *testing.T) *domain.Subscription {
	t.Helper()
	sub, err := domain.Reconstitute("sub-1", "cust-1", "plan-1", 3000, domain.StatusActive, fixedNow.AddDate(0, 0, -15), 7)
	if err != nil {
		t.Fatalf("reconstitute: %v", err)
	}
	return sub
}

func TestInsert_PreparesWithoutExecuting(t *testing.T) {
	r := NewSubscriptionRepo(nil) // no DB needed: mutations never touch it
	sub := activeSub(t)

	mutation, err := r.Insert(sub)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	ex := &fakeExecutor{affected: 1}
	if len(ex.calls) != 0 {
		t.Fatal("preparing a mutation must not execute anything")
	}

	if err := mutation(context.Background(), ex); err != nil {
		t.Fatalf("mutation failed: %v", err)
	}
	if len(ex.calls) != 1 {
		t.Fatalf("want 1 exec, got %d", len(ex.calls))
	}
	args := ex.calls[0].args
	if args[0] != "sub-1" || args[1] != "cust-1" || args[2] != "plan-1" ||
		args[3] != int64(3000) || args[4] != string(domain.StatusActive) || args[6] != int64(7) {
		t.Fatalf("insert args mismatch: %v", args)
	}
}

func TestInsert_CapturesValuesAtPrepareTime(t *testing.T) {
	r := NewSubscriptionRepo(nil)
	sub := activeSub(t)

	mutation, err := r.Insert(sub)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// The aggregate changes after the mutation was prepared...
	if _, err := sub.Cancel(fixedNow); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	ex := &fakeExecutor{affected: 1}
	if err := mutation(context.Background(), ex); err != nil {
		t.Fatalf("mutation failed: %v", err)
	}
	// ...but the prepared write is immutable: it still inserts ACTIVE.
	if got := ex.calls[0].args[4]; got != string(domain.StatusActive) {
		t.Fatalf("mutation must capture values at prepare time, got status %v", got)
	}
}

func TestUpdateStatus_OptimisticLock(t *testing.T) {
	r := NewSubscriptionRepo(nil)
	sub := activeSub(t)
	if _, err := sub.Cancel(fixedNow); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	mutation, err := r.UpdateStatus(sub)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	t.Run("version matches: update succeeds", func(t *testing.T) {
		ex := &fakeExecutor{affected: 1}
		if err := mutation(context.Background(), ex); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		args := ex.calls[0].args
		// status, id, version loaded with the aggregate
		if args[0] != string(domain.StatusCancelled) || args[1] != "sub-1" || args[2] != int64(7) {
			t.Fatalf("update args mismatch: %v", args)
		}
	})

	t.Run("zero rows affected: concurrent modification", func(t *testing.T) {
		// In Go, an UPDATE matching no rows is NOT an error — without
		// the RowsAffected check a lost update would pass silently.
		ex := &fakeExecutor{affected: 0}
		err := mutation(context.Background(), ex)
		if !errors.Is(err, domain.ErrConcurrentModification) {
			t.Fatalf("want ErrConcurrentModification, got %v", err)
		}
	})
}

func TestOutboxInsert_SerializesEvents(t *testing.T) {
	r := NewSubscriptionRepo(nil)
	event := domain.SubscriptionCancelledEvent{
		SubscriptionID: "sub-1",
		CustomerID:     "cust-1",
		RefundCents:    1500,
		At:             fixedNow,
	}

	mutations, err := r.OutboxInsert(event)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mutations) != 1 {
		t.Fatalf("want 1 mutation, got %d", len(mutations))
	}

	ex := &fakeExecutor{affected: 1}
	if err := mutations[0](context.Background(), ex); err != nil {
		t.Fatalf("mutation failed: %v", err)
	}

	args := ex.calls[0].args
	if args[0] != "subscription.cancelled" || args[1] != "sub-1" {
		t.Fatalf("outbox routing args mismatch: %v", args)
	}

	// The persisted wire format is pinned by the repo's payload DTO
	// (snake_case), independent of domain field names — and stored as a
	// string, not []byte (lib/pq would encode []byte as bytea, which
	// Postgres rejects for JSONB).
	raw, ok := args[2].(string)
	if !ok {
		t.Fatalf("payload must be a string, got %T", args[2])
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("payload is not valid JSON: %v", err)
	}
	if decoded["refund_cents"] != float64(1500) || decoded["subscription_id"] != "sub-1" {
		t.Fatalf("payload mismatch: %v", decoded)
	}
}

var subscriptionColumns = []string{"id", "customer_id", "plan_id", "price_cents", "status", "start_date", "version"}

func TestGetByID_Found(t *testing.T) {
	conn := &stubConn{rows: &stubRows{
		cols: subscriptionColumns,
		data: [][]driver.Value{
			{"sub-1", "cust-1", "plan-1", int64(3000), "ACTIVE", fixedNow.AddDate(0, 0, -15), int64(7)},
		},
	}}
	r := NewSubscriptionRepo(newStubDB(t, conn))

	sub, err := r.GetByID(context.Background(), "sub-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sub.ID() != "sub-1" || sub.CustomerID() != "cust-1" || sub.PlanID() != "plan-1" ||
		sub.Price() != 3000 || sub.Status() != domain.StatusActive || sub.Version() != 7 {
		t.Fatalf("hydrated aggregate mismatch: %+v", sub)
	}
}

func TestGetByID_NotFound(t *testing.T) {
	r := NewSubscriptionRepo(newStubDB(t, &stubConn{})) // empty result set

	_, err := r.GetByID(context.Background(), "missing")
	if !errors.Is(err, domain.ErrSubscriptionNotFound) {
		t.Fatalf("want ErrSubscriptionNotFound, got %v", err)
	}
}

func TestGetByID_CorruptedRowFailsLoudly(t *testing.T) {
	conn := &stubConn{rows: &stubRows{
		cols: subscriptionColumns,
		data: [][]driver.Value{
			// Unknown status in storage must not hydrate into an
			// aggregate that Cancel would happily refund.
			{"sub-1", "cust-1", "plan-1", int64(3000), "PAUSED", fixedNow, int64(1)},
		},
	}}
	r := NewSubscriptionRepo(newStubDB(t, conn))

	_, err := r.GetByID(context.Background(), "sub-1")
	if !errors.Is(err, domain.ErrInvalidArgument) {
		t.Fatalf("want ErrInvalidArgument for corrupted row, got %v", err)
	}
}

type unmappedEvent struct{}

func (unmappedEvent) EventName() string     { return "subscription.unmapped" }
func (unmappedEvent) AggregateID() string   { return "sub-1" }
func (unmappedEvent) OccurredAt() time.Time { return fixedNow }

func TestOutboxInsert_RejectsUnmappedEventTypes(t *testing.T) {
	r := NewSubscriptionRepo(nil)
	// A new event type must fail loudly until it gets an explicit
	// payload mapping — never ship an accidental schema.
	if _, err := r.OutboxInsert(unmappedEvent{}); err == nil {
		t.Fatal("want error for event type without a payload mapping")
	}
}

func TestOutboxInsert_NoEventsNoMutations(t *testing.T) {
	r := NewSubscriptionRepo(nil)
	mutations, err := r.OutboxInsert()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mutations) != 0 {
		t.Fatalf("want no mutations, got %d", len(mutations))
	}
}
