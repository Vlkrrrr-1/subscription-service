package repo

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Vlkrrrr-1/subscription-service/contracts"
)

// Committer applies mutations inside a single database transaction. It
// is the only component in the bounded context that executes writes:
// repositories prepare, the Committer applies.
type Committer struct {
	db *sql.DB
}

var _ contracts.Committer = (*Committer)(nil)

// NewCommitter builds the Committer over the same database handle the
// repository reads from.
func NewCommitter(db *sql.DB) *Committer {
	return &Committer{db: db}
}

// Apply runs every mutation against one transaction and commits only if
// all of them succeed. Any failure rolls the whole unit of work back —
// a state change can never be persisted without its outbox events, and
// vice versa.
func (c *Committer) Apply(ctx context.Context, mutations ...contracts.Mutation) error {
	if len(mutations) == 0 {
		return nil
	}

	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	// The deferred Rollback covers every exit: a failed mutation, a
	// panicking mutation, and context cancellation. After a successful
	// Commit it returns ErrTxDone, which is safe to ignore.
	defer func() { _ = tx.Rollback() }()

	executor := txExecutor{tx: tx}
	for _, mutation := range mutations {
		if err := mutation(ctx, executor); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// txExecutor adapts *sql.Tx to the narrow contracts.Executor surface, so
// mutations can write but can never commit, roll back, or escape the
// transaction.
type txExecutor struct {
	tx *sql.Tx
}

var _ contracts.Executor = txExecutor{}

func (e txExecutor) ExecContext(ctx context.Context, query string, args ...any) (contracts.Result, error) {
	res, err := e.tx.ExecContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return res, nil
}
