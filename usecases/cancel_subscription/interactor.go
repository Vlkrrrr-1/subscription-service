// Package cancel_subscription implements the "cancel subscription" use
// case: load the aggregate, let the domain cancel itself (invariants and
// refund calculation live there), and commit the status change together
// with the SubscriptionCancelledEvent outbox record in one transaction.
//
// The refund HTTP call deliberately does NOT happen here. An external
// call cannot take part in a database transaction, so the cancellation
// is made durable first (state + outbox event, atomically) and an
// asynchronous dispatcher delivers the refund with retries and an
// idempotency key. See ANSWERS.md Q1/Q2.
package cancel_subscription

import (
	"context"
	"fmt"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
	"github.com/Vlkrrrr-1/subscription-service/domain"
)

type Request struct {
	SubscriptionID string
}

// Response reports the refund that was fixed at cancellation time (the
// amount recorded in the outbox event, not a value to be recomputed).
type Response struct {
	SubscriptionID string
	Status         domain.Status
	RefundCents    domain.Money
}

// Interactor orchestrates cancellation over the contracts ports. Note
// the absence of a BillingClient dependency — refund delivery is the
// outbox dispatcher's job, not this use case's.
type Interactor struct {
	repo      contracts.SubscriptionRepository
	committer contracts.Committer
	clock     contracts.Clock
}

// New wires the interactor's ports.
func New(
	repo contracts.SubscriptionRepository,
	committer contracts.Committer,
	clock contracts.Clock,
) *Interactor {
	return &Interactor{repo: repo, committer: committer, clock: clock}
}

// Execute loads the aggregate, cancels it (the domain fixes the refund
// and records the event) and commits the status change atomically with
// the outbox record.
func (i *Interactor) Execute(ctx context.Context, req Request) (Response, error) {
	sub, err := i.repo.GetByID(ctx, req.SubscriptionID)
	if err != nil {
		return Response{}, fmt.Errorf("load subscription %q: %w", req.SubscriptionID, err)
	}

	refund, err := sub.Cancel(i.clock.Now())
	if err != nil {
		// Domain invariant violation (e.g. already cancelled): no
		// state was changed, nothing to commit.
		return Response{}, err
	}

	update, err := i.repo.UpdateStatus(sub)
	if err != nil {
		return Response{}, fmt.Errorf("prepare status update: %w", err)
	}
	outbox, err := i.repo.OutboxInsert(sub.PullEvents()...)
	if err != nil {
		return Response{}, fmt.Errorf("prepare outbox: %w", err)
	}

	mutations := append([]contracts.Mutation{update}, outbox...)
	if err := i.committer.Apply(ctx, mutations...); err != nil {
		return Response{}, fmt.Errorf("commit cancel subscription: %w", err)
	}

	return Response{SubscriptionID: sub.ID(), Status: sub.Status(), RefundCents: refund}, nil
}
