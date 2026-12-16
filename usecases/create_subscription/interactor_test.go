package create_subscription

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
	"github.com/Vlkrrrr-1/subscription-service/domain"
)

var fixedNow = time.Date(2026, 6, 16, 10, 0, 0, 0, time.UTC)

// --- hand-written mocks over contracts interfaces ---------------------

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

type fixedIDs struct{ id string }

func (g fixedIDs) NewID() string { return g.id }

type billingMock struct {
	valid       bool
	err         error
	validatedID string
}

func (b *billingMock) ValidateCustomer(_ context.Context, customerID string) (bool, error) {
	b.validatedID = customerID
	return b.valid, b.err
}

func (b *billingMock) Refund(context.Context, contracts.RefundRequest) error {
	panic("Refund must not be called by the create use case")
}

type repoMock struct {
	insertedSub  *domain.Subscription
	outboxEvents []domain.Event
}

func (r *repoMock) GetByID(context.Context, string) (*domain.Subscription, error) {
	panic("GetByID must not be called by the create use case")
}

func (r *repoMock) Insert(sub *domain.Subscription) (contracts.Mutation, error) {
	r.insertedSub = sub
	return func(context.Context, contracts.Executor) error { return nil }, nil
}

func (r *repoMock) UpdateStatus(*domain.Subscription) (contracts.Mutation, error) {
	panic("UpdateStatus must not be called by the create use case")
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
	applied  int
	calls    int
	applyErr error
}

func (c *committerMock) Apply(_ context.Context, muts ...contracts.Mutation) error {
	c.calls++
	c.applied += len(muts)
	return c.applyErr
}

func validRequest() Request {
	return Request{CustomerID: "cust-1", PlanID: "plan-1", PriceCents: 2999}
}

// --- success -----------------------------------------------------------

func TestExecute_Success(t *testing.T) {
	billing := &billingMock{valid: true}
	repo := &repoMock{}
	committer := &committerMock{}
	uc := New(repo, billing, committer, fixedClock{fixedNow}, fixedIDs{"id-42"})

	resp, err := uc.Execute(context.Background(), validRequest())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.SubscriptionID != "id-42" { // exact: id generation is injected
		t.Fatalf("want id-42, got %q", resp.SubscriptionID)
	}
	if resp.Status != domain.StatusActive {
		t.Fatalf("want %s, got %s", domain.StatusActive, resp.Status)
	}
	if billing.validatedID != "cust-1" {
		t.Fatalf("customer must be validated before creation, validated %q", billing.validatedID)
	}

	if repo.insertedSub == nil || repo.insertedSub.ID() != "id-42" {
		t.Fatal("insert mutation was not prepared for the new aggregate")
	}
	if committer.calls != 1 || committer.applied != 2 { // insert + created event, one transaction
		t.Fatalf("want one Apply with 2 mutations, got calls=%d applied=%d", committer.calls, committer.applied)
	}

	if len(repo.outboxEvents) != 1 {
		t.Fatalf("want 1 outbox event, got %d", len(repo.outboxEvents))
	}
	ev, ok := repo.outboxEvents[0].(domain.SubscriptionCreatedEvent)
	if !ok {
		t.Fatalf("want SubscriptionCreatedEvent, got %T", repo.outboxEvents[0])
	}
	if ev.SubscriptionID != "id-42" || ev.CustomerID != "cust-1" ||
		ev.PlanID != "plan-1" || ev.PriceCents != 2999 || !ev.At.Equal(fixedNow) {
		t.Fatalf("event fields mismatch: %+v", ev)
	}
}

// --- invalid customer vs billing outage: two DIFFERENT failures --------

func TestExecute_InvalidCustomer(t *testing.T) {
	billing := &billingMock{valid: false}
	repo := &repoMock{}
	committer := &committerMock{}
	uc := New(repo, billing, committer, fixedClock{fixedNow}, fixedIDs{"id-1"})

	_, err := uc.Execute(context.Background(), validRequest())
	if !errors.Is(err, domain.ErrInvalidCustomer) {
		t.Fatalf("want ErrInvalidCustomer, got %v", err)
	}
	if repo.insertedSub != nil || committer.calls != 0 {
		t.Fatal("nothing must be persisted for an invalid customer")
	}
}

func TestExecute_BillingUnavailable(t *testing.T) {
	billing := &billingMock{err: errors.New("connection refused")}
	repo := &repoMock{}
	committer := &committerMock{}
	uc := New(repo, billing, committer, fixedClock{fixedNow}, fixedIDs{"id-1"})

	_, err := uc.Execute(context.Background(), validRequest())
	if !errors.Is(err, ErrCustomerValidationUnavailable) {
		t.Fatalf("want ErrCustomerValidationUnavailable, got %v", err)
	}
	// The business-critical distinction: an outage is NOT an invalid
	// customer — and it must never create a subscription either.
	if errors.Is(err, domain.ErrInvalidCustomer) {
		t.Fatal("outage must not be reported as invalid customer")
	}
	if repo.insertedSub != nil || committer.calls != 0 {
		t.Fatal("nothing must be persisted while validation is unavailable")
	}
}

// --- domain invariants surface through the use case ---------------------

func TestExecute_InvalidPrice(t *testing.T) {
	billing := &billingMock{valid: true}
	uc := New(&repoMock{}, billing, &committerMock{}, fixedClock{fixedNow}, fixedIDs{"id-1"})

	req := validRequest()
	req.PriceCents = 0
	_, err := uc.Execute(context.Background(), req)
	if !errors.Is(err, domain.ErrInvalidPrice) {
		t.Fatalf("want ErrInvalidPrice, got %v", err)
	}
}

func TestExecute_CommitFails(t *testing.T) {
	commitErr := errors.New("tx failed")
	uc := New(&repoMock{}, &billingMock{valid: true}, &committerMock{applyErr: commitErr}, fixedClock{fixedNow}, fixedIDs{"id-1"})

	_, err := uc.Execute(context.Background(), validRequest())
	if !errors.Is(err, commitErr) {
		t.Fatalf("want commit error propagated, got %v", err)
	}
}
