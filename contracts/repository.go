// Package contracts defines the ports of the subscription bounded
// context: interfaces that use cases depend on and that infrastructure
// (repo/, adapters/) implements. Dependencies point inwards — this
// package imports only the domain and the standard library.
package contracts

import (
	"context"

	"github.com/Vlkrrrr-1/subscription-service/domain"
)

// Result is the minimal outcome surface a mutation may inspect (e.g. to
// detect an optimistic-lock conflict via the number of affected rows).
type Result interface {
	RowsAffected() (int64, error)
}

// Executor is the transactional write surface handed to mutations by the
// Committer. It deliberately exposes nothing but ExecContext, so a
// mutation cannot commit, roll back, or start nested work.
type Executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (Result, error)
}

// Mutation is a single deferred write prepared by a repository.
//
// Repositories build mutations but NEVER execute them; the Committer
// applies all mutations of a use case inside one transaction. This keeps
// the aggregate state change and its outbox events atomic, and keeps
// repositories free of side effects.
type Mutation func(ctx context.Context, ex Executor) error

// Committer applies mutations atomically: all of them run inside a
// single transaction, which is committed only if every mutation
// succeeds.
type Committer interface {
	Apply(ctx context.Context, mutations ...Mutation) error
}

// SubscriptionRepository loads subscription aggregates and prepares
// mutations for their changes. Reads execute immediately; writes are
// returned as mutations and applied by the Committer.
type SubscriptionRepository interface {
	// GetByID loads the aggregate or returns
	// domain.ErrSubscriptionNotFound.
	GetByID(ctx context.Context, id string) (*domain.Subscription, error)

	// Insert returns a mutation that persists a new aggregate.
	Insert(sub *domain.Subscription) (Mutation, error)

	// UpdateStatus returns a mutation that persists the aggregate's
	// current status using optimistic locking: it fails with
	// domain.ErrConcurrentModification if the stored version differs
	// from the one the aggregate was loaded with.
	//
	// An aggregate is single-use per unit of work: a successful Apply
	// bumps the stored version, so the in-memory instance is stale
	// afterwards — reload it before preparing further mutations.
	UpdateStatus(sub *domain.Subscription) (Mutation, error)

	// OutboxInsert returns mutations that append the given domain
	// events to the transactional outbox. Committed together with the
	// state change, consumed asynchronously by a dispatcher.
	OutboxInsert(events ...domain.Event) ([]Mutation, error)
}
