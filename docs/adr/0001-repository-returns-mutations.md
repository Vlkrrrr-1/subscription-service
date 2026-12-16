# ADR 0001: Repository returns mutations; the Committer is the only writer

## Status
Accepted

## Context
A cancellation changes aggregate state **and** must produce a
`SubscriptionCancelledEvent` for downstream refund delivery. If the
repository executed its own writes (the classic `repo.Save()`), the
status update and the outbox insert would be separate statements with no
shared transaction — a crash between them loses either the state change
or the refund obligation.

## Decision
Repositories **prepare** writes and return them as `contracts.Mutation`
values (closures over an abstract `Executor`). They never execute
anything. The use case collects all mutations of one business operation
and hands them to `contracts.Committer`, whose single implementation
(`repo.Committer`) runs them inside **one** database transaction.

Mutations capture aggregate values at prepare time, so a prepared write
is immutable. The `Executor` surface is deliberately narrow
(`ExecContext` only): a mutation cannot commit, roll back or escape the
transaction.

## Consequences
- State change + outbox event are atomic by construction.
- Use cases stay testable with plain fakes: mutations are opaque values,
  and "what got committed" is assertable without a database.
- Mutations are testable against a fake `Executor` — no sqlmock needed.
- Reads (`GetByID`) still execute immediately; only writes are deferred.
