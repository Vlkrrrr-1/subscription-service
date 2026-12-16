// Package repo contains the persistence implementations of the
// contracts ports. The repository prepares mutations; the Committer is
// the only component that executes writes, always inside a single
// transaction.
package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
	"github.com/Vlkrrrr-1/subscription-service/domain"
)

// SubscriptionRepo loads subscription aggregates and prepares SQL
// mutations for their changes. It never applies a write itself: every
// returned contracts.Mutation is executed by the Committer, so a status
// change and its outbox events land in one transaction.
type SubscriptionRepo struct {
	db *sql.DB
}

// Compile-time check: the concrete repository satisfies the port the use
// cases depend on.
var _ contracts.SubscriptionRepository = (*SubscriptionRepo)(nil)

// NewSubscriptionRepo builds the repository over the given database
// handle; the handle is used for reads only — writes go through the
// Committer.
func NewSubscriptionRepo(db *sql.DB) *SubscriptionRepo {
	return &SubscriptionRepo{db: db}
}

// GetByID loads the aggregate. Explicit column list — SELECT * with a
// positional Scan breaks silently when the schema changes.
func (r *SubscriptionRepo) GetByID(ctx context.Context, id string) (*domain.Subscription, error) {
	const query = `SELECT id, customer_id, plan_id, price_cents, status, start_date, version
	               FROM subscriptions
	               WHERE id = $1`

	var (
		subID, customerID, planID, status string
		priceCents, version               int64
		startDate                         time.Time
	)
	err := r.db.QueryRowContext(ctx, query, id).
		Scan(&subID, &customerID, &planID, &priceCents, &status, &startDate, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrSubscriptionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load subscription %q: %w", id, err)
	}

	sub, err := domain.Reconstitute(
		subID, customerID, planID,
		domain.Money(priceCents), domain.Status(status), startDate, version,
	)
	if err != nil {
		// The row exists but violates domain basics (unknown status,
		// non-positive price): corrupted data must fail loudly here,
		// not surface later as a bogus refund.
		return nil, fmt.Errorf("corrupted subscription row %q: %w", id, err)
	}
	return sub, nil
}

// Insert returns a mutation that persists a new aggregate. Field values
// are captured at prepare time, so the mutation is immutable once built.
func (r *SubscriptionRepo) Insert(sub *domain.Subscription) (contracts.Mutation, error) {
	if sub == nil {
		return nil, fmt.Errorf("%w: subscription is nil", domain.ErrInvalidArgument)
	}
	const query = `INSERT INTO subscriptions (id, customer_id, plan_id, price_cents, status, start_date, version)
	               VALUES ($1, $2, $3, $4, $5, $6, $7)`

	id, customerID, planID := sub.ID(), sub.CustomerID(), sub.PlanID()
	price, status, start, version := sub.Price(), sub.Status(), sub.StartDate(), sub.Version()

	return func(ctx context.Context, ex contracts.Executor) error {
		if _, err := ex.ExecContext(ctx, query,
			id, customerID, planID, int64(price), string(status), start, version); err != nil {
			return fmt.Errorf("insert subscription %q: %w", id, err)
		}
		return nil
	}, nil
}

// UpdateStatus returns a mutation that persists the aggregate's status
// under optimistic locking: the WHERE clause pins the version the
// aggregate was loaded with, and zero affected rows means a concurrent
// writer won — the transaction must roll back. Note that in Go an UPDATE
// matching no rows is NOT an error, so RowsAffected must be checked
// explicitly.
func (r *SubscriptionRepo) UpdateStatus(sub *domain.Subscription) (contracts.Mutation, error) {
	if sub == nil {
		return nil, fmt.Errorf("%w: subscription is nil", domain.ErrInvalidArgument)
	}
	const query = `UPDATE subscriptions
	               SET status = $1, version = version + 1
	               WHERE id = $2 AND version = $3`

	id, status, version := sub.ID(), sub.Status(), sub.Version()

	return func(ctx context.Context, ex contracts.Executor) error {
		res, err := ex.ExecContext(ctx, query, string(status), id, version)
		if err != nil {
			return fmt.Errorf("update subscription %q status: %w", id, err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("update subscription %q status: rows affected: %w", id, err)
		}
		if affected == 0 {
			return fmt.Errorf("subscription %q at version %d: %w", id, version, domain.ErrConcurrentModification)
		}
		return nil
	}, nil
}

// Outbox payload DTOs pin the persisted wire format independently of
// domain field names: a rename inside the domain must be a visible
// mapping change here, never a silent format change for events already
// sitting unprocessed in the table.
type subscriptionCreatedPayload struct {
	SubscriptionID string    `json:"subscription_id"`
	CustomerID     string    `json:"customer_id"`
	PlanID         string    `json:"plan_id"`
	PriceCents     int64     `json:"price_cents"`
	At             time.Time `json:"at"`
}

type subscriptionCancelledPayload struct {
	SubscriptionID string    `json:"subscription_id"`
	CustomerID     string    `json:"customer_id"`
	RefundCents    int64     `json:"refund_cents"`
	At             time.Time `json:"at"`
}

func eventPayload(event domain.Event) (any, error) {
	switch e := event.(type) {
	case domain.SubscriptionCreatedEvent:
		return subscriptionCreatedPayload{
			SubscriptionID: e.SubscriptionID,
			CustomerID:     e.CustomerID,
			PlanID:         e.PlanID,
			PriceCents:     int64(e.PriceCents),
			At:             e.At,
		}, nil
	case domain.SubscriptionCancelledEvent:
		return subscriptionCancelledPayload{
			SubscriptionID: e.SubscriptionID,
			CustomerID:     e.CustomerID,
			RefundCents:    int64(e.RefundCents),
			At:             e.At,
		}, nil
	default:
		// A new event type must get an explicit payload mapping before
		// it can reach the outbox — failing loudly here beats shipping
		// an accidental schema.
		return nil, fmt.Errorf("%w: no outbox payload mapping for event %T", domain.ErrInvalidArgument, event)
	}
}

// OutboxInsert serializes domain events into outbox rows. The returned
// mutations are committed in the same transaction as the state change —
// that atomicity is the whole point of the transactional outbox: the
// event exists if and only if the state change does.
func (r *SubscriptionRepo) OutboxInsert(events ...domain.Event) ([]contracts.Mutation, error) {
	const query = `INSERT INTO outbox_events (event_name, aggregate_id, payload, occurred_at)
	               VALUES ($1, $2, $3, $4)`

	mutations := make([]contracts.Mutation, 0, len(events))
	for _, event := range events {
		dto, err := eventPayload(event)
		if err != nil {
			return nil, err
		}
		payload, err := json.Marshal(dto)
		if err != nil {
			return nil, fmt.Errorf("marshal event %s: %w", event.EventName(), err)
		}
		name, aggregateID, occurredAt := event.EventName(), event.AggregateID(), event.OccurredAt()

		mutations = append(mutations, func(ctx context.Context, ex contracts.Executor) error {
			// string, not []byte: lib/pq encodes []byte as bytea,
			// which Postgres rejects for a JSONB column.
			if _, err := ex.ExecContext(ctx, query, name, aggregateID, string(payload), occurredAt); err != nil {
				return fmt.Errorf("insert outbox event %s for %q: %w", name, aggregateID, err)
			}
			return nil
		})
	}
	return mutations, nil
}
