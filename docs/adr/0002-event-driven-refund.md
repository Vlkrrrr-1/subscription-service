# ADR 0002: Refund delivery is event-driven via the transactional outbox

## Status
Accepted

## Context
Cancelling a subscription requires refunding the customer through an
external HTTP API. An HTTP call cannot participate in a database
transaction: whichever order you choose (refund-then-commit or
commit-then-refund), a crash between the two steps either refunds
without cancelling or cancels without refunding. The original code did
both wrongs at once — fire-and-forget refund *before* the status update,
with the error ignored.

## Decision
`Cancel` commits the status change and a `SubscriptionCancelledEvent`
outbox row **atomically** (ADR 0001). The refund amount is computed by
the aggregate and fixed in the event at cancellation time. An
asynchronous dispatcher (out of scope here — design in ANSWERS.md Q2)
polls the outbox and calls `BillingClient.Refund` with an idempotency
key derived from the subscription id, retrying with backoff; after
exhausting retries the event goes to a dead-letter state with an alert —
a monetary obligation is never silently dropped.

This is option **D** of Q1: a separate reaction to
`SubscriptionCancelledEvent`, not an inline call in the use case.

## Consequences
- Cancellation is durable and fast; refund delivery is guaranteed
  (at-least-once + idempotency = effectively once).
- There is a visible consistency window: status is CANCELLED while the
  refund is still in flight. That window is observable in the outbox
  (`processed_at IS NULL`) and acceptable to the business.
- The cancel use case needs no `BillingClient` dependency at all, which
  keeps its unit tests free of refund concerns.
