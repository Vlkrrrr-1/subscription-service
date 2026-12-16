# Subscription Service — Senior Backend Assessment (Task 2)

A Subscription Management bounded context in Go: review of the broken
implementation ([REVIEW.md](REVIEW.md), 24 issues), the redesigned
architecture (this repo), and the design Q&A ([ANSWERS.md](ANSWERS.md)).

```
domain/     the aggregate: private fields, invariants, events, refund policy
contracts/  ports: Repository (returns mutations), Committer, BillingClient, Clock, IDGenerator
usecases/   create_subscription, cancel_subscription — orchestration over ports (+ unit tests)
repo/       SQL implementations: mutation-preparing repository, transactional Committer
adapters/   HTTP billing client, system clock, uuid generator
migrations/ schema: subscriptions + transactional outbox
docs/adr/   the two decisions worth recording
```

## Layers and the dependency rule

```mermaid
graph LR
    subgraph outer [infrastructure]
        REPO[repo<br/>SQL mutations + Committer]
        AD[adapters<br/>HTTP billing, clock, uuid]
    end
    subgraph app [application]
        UC[usecases<br/>create / cancel]
    end
    subgraph core [core]
        CT[contracts<br/>ports]
        DM[domain<br/>aggregate + events]
    end
    UC --> CT
    UC --> DM
    CT --> DM
    REPO --> CT
    REPO --> DM
    AD --> CT
```

Arrows are compile-time imports; they only point inwards. The domain
imports nothing but the standard library and never reads the wall clock.
Use cases see interfaces only; every implementation carries a
compile-time check (`var _ contracts.X = (*Impl)(nil)`).

## The two decisions that shape everything

**1. Repositories prepare, the Committer applies** ([ADR 0001](docs/adr/0001-repository-returns-mutations.md)).
Repository write methods return `contracts.Mutation` values and never
touch the database. The use case collects the mutations of one business
operation; `Committer.Apply` runs them in a single transaction. This
makes "status change + outbox event" atomic by construction and keeps
use case tests database-free.

**2. The refund is event-driven** ([ADR 0002](docs/adr/0002-event-driven-refund.md), ANSWERS Q1/Q2).
An HTTP call cannot be part of a DB transaction, so `Cancel` never calls
billing. It commits the state change together with a
`SubscriptionCancelledEvent` outbox row — the refund amount fixed at
cancellation time — and an async dispatcher delivers it with retries and
an idempotency key:

```mermaid
sequenceDiagram
    participant C as Caller
    participant UC as cancel usecase
    participant D as domain
    participant CM as Committer
    participant DB as DB (one tx)
    participant DP as outbox dispatcher (async)
    participant B as billing API

    C->>UC: Execute(subID)
    UC->>D: Cancel(clock.Now())
    D-->>UC: refund fixed + CancelledEvent recorded
    UC->>CM: Apply(update status, insert outbox event)
    CM->>DB: BEGIN … UPDATE + INSERT … COMMIT
    UC-->>C: cancelled, refund amount
    Note over DP,B: later, decoupled from the request
    DP->>B: Refund(amount, idempotency key) — retries w/ backoff
    DP->>DB: mark processed / dead-letter + alert
```

The dispatcher itself is deliberately **not implemented**: the polling
loop is mechanical, while the part that matters — retry schedule,
dead-lettering, idempotency — is specified in ANSWERS.md Q2.

## Money and time

- Money is `int64` cents end to end — domain, contracts, SQL schema, and
  the JSON wire format towards billing. No float64 anywhere.
- Refund math: integer-only, multiply before divide, clamped to
  `[0, price]` (never negative), remainder rounds up — in the customer's
  favour. Table-tested at the boundaries (day 0/1/29/30/45, partial
  days, clock skew, non-UTC zones).
- Time and ids are ports (`Clock`, `IDGenerator`): every test asserts
  exact values, not `> 0`.

## Running

```bash
go test ./... -count=1 -race   # all unit tests, no DB or network needed
go vet ./... && gofmt -l .
```

CI runs the same checks plus a build step on every pull request and
every push to main.

## Deliberately out of scope

| Not here | Why |
|---|---|
| HTTP server / router / OpenAPI | the task is the bounded context; use cases are the public surface, transport is a thin consumer |
| outbox dispatcher implementation | the loop is mechanical; its retry/dead-letter/idempotency policy is specified in ANSWERS Q2 |
| create-path idempotency token | identified in REVIEW Issue 21; the token source and uniqueness rule are product decisions, flagged rather than guessed |
| DI framework / docker-compose | wiring is a composition-root concern; nothing here needs a container to be understood |
| plan management, real billing periods, server-side price resolution | the plan's context owns period and price (REVIEW Issues 16–17); the fixed 30-day simplification is documented at its single definition site |
| multi-currency | `Money` is minor units; currency would arrive with the plan, conversion logic belongs elsewhere |
