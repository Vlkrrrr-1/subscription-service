package cancel_subscription

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
	"github.com/Vlkrrrr-1/subscription-service/domain"
)

// fixedNow makes every time-dependent assertion exact: with an injected
// clock the refund for "15 of 30 days used" is a precise number of
// cents, not an approximation.
var fixedNow = time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC)

// --- hand-written mocks over contracts interfaces ---------------------
// The unit under test is the interactor; it must be testable with plain
// fakes of its ports — no database, no HTTP, no sqlmock.

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

type repoMock struct {
	sub    *domain.Subscription
	getErr error

	updateCalled bool
	outboxEvents []domain.Event
}

func (r *repoMock) GetByID(_ context.Context, id string) (*domain.Subscription, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	return r.sub, nil
}

func (r *repoMock) Insert(*domain.Subscription) (contracts.Mutation, error) {
	panic("Insert must not be called by the cancel use case")
}

func (r *repoMock) UpdateStatus(sub *domain.Subscription) (contracts.Mutation, error) {
	r.updateCalled = true
	return func(context.Context, contracts.Executor) error { return nil }, nil
}

func (r *repoMock) OutboxInsert(events ...domain.Event) ([]contracts.Mutation, error) {
	r.outboxEvents = append(r.outboxEvents, events...)
	muts := make([]contracts.Mutation, len(events))
	for i := range muts {
		muts[i] = func(context.Context, contracts.Executor) error { return nil }
	}
	return muts, nil
}

type committerMock struct {
	applied  int // mutations received
	calls    int
	applyErr error
}

func (c *committerMock) Apply(_ context.Context, muts ...contracts.Mutation) error {
	c.calls++
	c.applied += len(muts)
	return c.applyErr
}

// activeSub reconstitutes an aggregate as the repository would: loaded
// from storage, no pending events.
func activeSub(price domain.Money, startedDaysAgo int) *domain.Subscription {
	start := fixedNow.AddDate(0, 0, -startedDaysAgo)
	return mustReconstitute(domain.Reconstitute("sub-1", "cust-1", "plan-1", price, domain.StatusActive, start, 1))
}

func cancelledSub() *domain.Subscription {
	return mustReconstitute(domain.Reconstitute("sub-1", "cust-1", "plan-1", 3000, domain.StatusCancelled, fixedNow.AddDate(0, 0, -5), 2))
}

func mustReconstitute(sub *domain.Subscription, err error) *domain.Subscription {
	if err != nil {
		panic(err)
	}
	return sub
}

// --- Q4 scenario 1: success path --------------------------------------

func TestExecute_Success(t *testing.T) {
	repo := &repoMock{sub: activeSub(3000, 15)}
	committer := &committerMock{}
	uc := New(repo, committer, fixedClock{fixedNow})

	resp, err := uc.Execute(context.Background(), Request{SubscriptionID: "sub-1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Status != domain.StatusCancelled {
		t.Fatalf("want status %s, got %s", domain.StatusCancelled, resp.Status)
	}
	if resp.RefundCents != 1500 { // 3000 * 15/30 — exact, thanks to the fixed clock
		t.Fatalf("want refund 1500, got %d", resp.RefundCents)
	}
	if !repo.updateCalled {
		t.Fatal("UpdateStatus mutation was not prepared")
	}
	if committer.calls != 1 {
		t.Fatalf("want exactly one atomic Apply, got %d", committer.calls)
	}
	if committer.applied != 2 { // status update + outbox event, one transaction
		t.Fatalf("want 2 mutations applied atomically, got %d", committer.applied)
	}
}

// --- Q4 scenario 2: already cancelled ---------------------------------

func TestExecute_AlreadyCancelled(t *testing.T) {
	repo := &repoMock{sub: cancelledSub()}
	committer := &committerMock{}
	uc := New(repo, committer, fixedClock{fixedNow})

	_, err := uc.Execute(context.Background(), Request{SubscriptionID: "sub-1"})
	if !errors.Is(err, domain.ErrAlreadyCancelled) {
		t.Fatalf("want ErrAlreadyCancelled, got %v", err)
	}
	// The error path must be a strict no-op: nothing prepared, nothing
	// committed, no outbox event, no refund triggered.
	if repo.updateCalled {
		t.Fatal("UpdateStatus must not be called")
	}
	if len(repo.outboxEvents) != 0 {
		t.Fatalf("no outbox events expected, got %d", len(repo.outboxEvents))
	}
	if committer.calls != 0 {
		t.Fatal("Committer.Apply must not be called")
	}
}

// --- Q4 scenario 3: refund calculation correctness ---------------------

func TestExecute_RefundCalculation(t *testing.T) {
	tests := []struct {
		name    string
		price   domain.Money
		daysAgo int
		want    domain.Money
	}{
		{"half period", 3000, 15, 1500},
		{"non-divisible cents survive: 999*20/30", 999, 10, 666},
		{"remainder rounds up for customer: 1000*23/30", 1000, 7, 767},
		{"past period clamps to zero, never negative", 1000, 45, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &repoMock{sub: activeSub(tt.price, tt.daysAgo)}
			uc := New(repo, &committerMock{}, fixedClock{fixedNow})

			resp, err := uc.Execute(context.Background(), Request{SubscriptionID: "sub-1"})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp.RefundCents != tt.want {
				t.Fatalf("want %d cents, got %d", tt.want, resp.RefundCents)
			}
		})
	}
}

// --- Q4 scenario 4: outbox event created ------------------------------

func TestExecute_OutboxEventCreated(t *testing.T) {
	repo := &repoMock{sub: activeSub(3000, 15)}
	committer := &committerMock{}
	uc := New(repo, committer, fixedClock{fixedNow})

	if _, err := uc.Execute(context.Background(), Request{SubscriptionID: "sub-1"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// "Outbox event created" means: the domain event reached the outbox
	// mutation — NOT that some HTTP refund call happened (it must not;
	// delivery is the dispatcher's job).
	if len(repo.outboxEvents) != 1 {
		t.Fatalf("want 1 outbox event, got %d", len(repo.outboxEvents))
	}
	ev, ok := repo.outboxEvents[0].(domain.SubscriptionCancelledEvent)
	if !ok {
		t.Fatalf("want SubscriptionCancelledEvent, got %T", repo.outboxEvents[0])
	}
	if ev.SubscriptionID != "sub-1" || ev.CustomerID != "cust-1" ||
		ev.RefundCents != 1500 || !ev.At.Equal(fixedNow) {
		t.Fatalf("event fields mismatch: %+v", ev)
	}
}

// --- failure propagation ----------------------------------------------

func TestExecute_NotFound(t *testing.T) {
	repo := &repoMock{getErr: domain.ErrSubscriptionNotFound}
	committer := &committerMock{}
	uc := New(repo, committer, fixedClock{fixedNow})

	_, err := uc.Execute(context.Background(), Request{SubscriptionID: "missing"})
	if !errors.Is(err, domain.ErrSubscriptionNotFound) {
		t.Fatalf("want ErrSubscriptionNotFound, got %v", err)
	}
	if committer.calls != 0 {
		t.Fatal("Committer.Apply must not be called")
	}
}

func TestExecute_CommitFails(t *testing.T) {
	repo := &repoMock{sub: activeSub(3000, 15)}
	commitErr := errors.New("tx failed")
	uc := New(repo, &committerMock{applyErr: commitErr}, fixedClock{fixedNow})

	_, err := uc.Execute(context.Background(), Request{SubscriptionID: "sub-1"})
	if !errors.Is(err, commitErr) {
		t.Fatalf("want commit error propagated, got %v", err)
	}
}
