// Package create_subscription implements the "create subscription" use
// case. The interactor orchestrates: validate the customer via the
// billing port, build the aggregate, and commit its insert together with
// its recorded events in one transaction. It depends on contracts
// interfaces only — never on concrete repo/adapter types.
package create_subscription

import (
	"context"
	"errors"
	"fmt"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
	"github.com/Vlkrrrr-1/subscription-service/domain"
)

// ErrCustomerValidationUnavailable is returned when the billing provider
// could not be reached or answered abnormally. It is deliberately
// distinct from domain.ErrInvalidCustomer: "we could not check" must
// never be reported as "customer is invalid" (and must never silently
// pass an unverified customer through).
var ErrCustomerValidationUnavailable = errors.New("customer validation unavailable")

// Request carries the use case input.
//
// PriceCents is accepted from the caller only because plan management is
// outside this bounded context; in a real system the price must be
// resolved from PlanID server-side, never trusted from a client
// (REVIEW.md, Issue 17).
type Request struct {
	CustomerID string
	PlanID     string
	PriceCents domain.Money
}

// Response is a plain DTO so callers do not hold a reference to the
// aggregate.
type Response struct {
	SubscriptionID string
	Status         domain.Status
}

// Interactor orchestrates subscription creation over the contracts
// ports.
type Interactor struct {
	repo      contracts.SubscriptionRepository
	billing   contracts.BillingClient
	committer contracts.Committer
	clock     contracts.Clock
	ids       contracts.IDGenerator
}

// New wires the interactor's ports.
func New(
	repo contracts.SubscriptionRepository,
	billing contracts.BillingClient,
	committer contracts.Committer,
	clock contracts.Clock,
	ids contracts.IDGenerator,
) *Interactor {
	return &Interactor{repo: repo, billing: billing, committer: committer, clock: clock, ids: ids}
}

// Execute validates the customer, builds the aggregate and commits its
// insert together with the recorded SubscriptionCreatedEvent in one
// transaction.
func (i *Interactor) Execute(ctx context.Context, req Request) (Response, error) {
	valid, err := i.billing.ValidateCustomer(ctx, req.CustomerID)
	if err != nil {
		return Response{}, fmt.Errorf("%w: %w", ErrCustomerValidationUnavailable, err)
	}
	if !valid {
		return Response{}, domain.ErrInvalidCustomer
	}

	sub, err := domain.NewSubscription(i.ids.NewID(), req.CustomerID, req.PlanID, req.PriceCents, i.clock.Now())
	if err != nil {
		return Response{}, fmt.Errorf("new subscription: %w", err)
	}

	insert, err := i.repo.Insert(sub)
	if err != nil {
		return Response{}, fmt.Errorf("prepare insert: %w", err)
	}
	outbox, err := i.repo.OutboxInsert(sub.PullEvents()...)
	if err != nil {
		return Response{}, fmt.Errorf("prepare outbox: %w", err)
	}

	mutations := append([]contracts.Mutation{insert}, outbox...)
	if err := i.committer.Apply(ctx, mutations...); err != nil {
		return Response{}, fmt.Errorf("commit create subscription: %w", err)
	}

	return Response{SubscriptionID: sub.ID(), Status: sub.Status()}, nil
}
