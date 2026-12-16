# Answers

The five questions are one story: Q1 decides *where* the refund call
lives, Q2 follows from that choice, Q3 fixes the amount the refund
carries, Q4 proves all of it with tests, and Q5 is the business cost of
pretending external calls can't fail. The code in this repository
implements exactly the answers below.

---

## Q1 — Where should the refund HTTP call happen?

**Choice: D — a separate reaction to `SubscriptionCancelledEvent`,
delivered through the transactional outbox.** (C is the acceptable
runner-up; A and B are wrong.)

**B) inside domain `Cancel()` — never.** The domain would need an HTTP
client, which ends its purity and its testability in one move. Worse, a
network call inside an aggregate method means business invariants hold
or break depending on provider latency. The domain's job is to decide
*that* a refund of *how much* is owed — it records that fact in the
event and stops there.

**A) inside the Cancel use case — the plausible trap.** It feels right
("orchestration lives in the use case") until you ask what happens on
partial failure. The use case commits a DB transaction *and* makes an
HTTP call; those two cannot be atomic in either order:
- refund first, then commit → crash after the refund leaves the
  subscription ACTIVE and refundable again (the original code's order);
- commit first, then refund → crash after commit loses the refund with
  no durable record that it was ever owed.
Retrying inside the request path also holds the user's request hostage
to the provider's latency.

**C) in the service layer after `committer.Apply()` succeeds —
acceptable, with eyes open.** The state change is at least durable
before money moves. But the refund still rides on the lifetime of this
process: a crash between `Apply()` and the HTTP call silently drops the
obligation, unless you *also* persist "refund pending" somewhere — at
which point you have reinvented half an outbox, poorly.

**D) event-driven.** `Cancel` commits two things in one transaction:
the status change and a `SubscriptionCancelledEvent` row in the outbox
(this atomicity is exactly why the repository returns mutations and the
committer applies them together — ADR 0001). A dispatcher polls the
outbox and calls `BillingClient.Refund` with an idempotency key.
Consequences:
- the refund obligation is as durable as the cancellation itself —
  crash-safe by construction;
- retries, backoff and dead-lettering live in one infrastructure
  component instead of every use case;
- the cancel use case needs no `BillingClient` at all (see its
  dependency list — that absence is the architecture working);
- the trade-off: a visible consistency window (cancelled, refund in
  flight) — acceptable, observable (`processed_at IS NULL`), and honest,
  unlike A which has the same window plus data loss.

## Q2 — `Cancel()` works but the refund API is down

**Status:** stays **CANCELLED**. The customer's decision was accepted
and is final; whether a downstream provider is up cannot change that.
Un-cancelling (or blocking cancellation) because a refund pipe is down
would hold the customer's intent hostage to our infrastructure — and
reverting a cancellation the customer was already told about is a worse
failure than a delayed refund. The obligation to pay is already durable in the outbox,
committed in the same transaction as the status.

**Retry: yes — but by the outbox dispatcher, never in the request
path.** The user's HTTP request must not hang on a dead provider.
Schedule: exponential backoff with jitter, e.g. 1m → 5m → 30m → 2h →
12h, bounded by an SLA of ~24h. Every attempt sends the same
`RefundRequest`: same idempotency key (derived from the subscription
id — one cancellation, one refund obligation), same amount — the one
**fixed in the event at cancellation time**, never recomputed (a
recomputed amount would differ on every retry; see Q3).

**After the retry budget ("3 retries") is exhausted:** the one
forbidden outcome is silence. The event moves to a **dead-letter**
state (`attempts` exceeded, still unprocessed), which:
1. fires an alert to the owning team — a refund obligation is a
   financial liability, its loss is an incident, not a log line;
2. lands in an operations queue for manual resolution with full context
   (subscription id, amount, attempts, last error);
3. stays idempotent — once the provider recovers, replaying the
   dead-lettered event is safe because of the key.

"Retry 3 times and log it" — the reflexive answer — silently drops
customer money into a log file. The number of retries is tunable; the
invariant is: **a refund obligation is never dropped, only delivered or
escalated.**

## Q3 — The two problems in the refund math

```go
daysUsed := time.Since(sub.StartDate).Hours() / 24
refundAmount := sub.Price * (30 - daysUsed) / 30
```

**1. Why `time.Since()` is wrong here.** It hides `time.Now()` — a read
of ambient global state — inside a money calculation:
- the result is not reproducible: the same cancellation yields a
  different amount every second it runs; after an incident you cannot
  recompute what the customer was owed;
- it is untestable: "refund correctness" (Q4) cannot be asserted
  exactly when the input changes between test runs;
- a retry recomputes a *different* amount than the original attempt —
  combined with the missing idempotency this creates mismatched
  duplicate refunds;
- and while `time.Since` itself is instant-based, the pattern invites a
  timezone bug one step away: store `start_date` without zone info
  (TIMESTAMP instead of TIMESTAMPTZ) and the recomputed duration shifts
  with server TZ config — the redesign closes the class with TIMESTAMPTZ
  in the schema and UTC normalization in the domain.
Time must enter as a value: the use case reads an injected `Clock` once
and passes `now` into the domain.

**2. Why float math is dangerous for money.** `Price` is `float64`:
binary floating point cannot represent most decimal fractions
(`0.1 + 0.2 ≠ 0.3`); every operation accumulates representation error;
equality checks lie; and the fractional `daysUsed` makes the amount
drift continuously. At scale the lost cents become reconciliation
failures with a real bank. Additionally, this exact formula goes
**negative** for `daysUsed > 30` — a cancellation can *charge* the
customer.

**Rewrite (int64 cents + injected clock)** — the implementation from
`domain/subscription.go` (doc comments condensed here for brevity):

```go
// Money is a monetary amount in integer minor units (cents).
type Money int64

const billingPeriodDays = 30 // simplification: fixed-length periods; period belongs to the plan in a real system

// refundAmount: whole days only; clamped to [0, price] (never
// negative); multiply before divide (integer division first would
// truncate); the remainder rounds up — in the customer's favour.
func (s *Subscription) refundAmount(now time.Time) Money {
	daysUsed := int64(now.UTC().Sub(s.startDate) / (24 * time.Hour))
	if daysUsed < 0 {
		daysUsed = 0 // clock skew: nothing used yet
	}

	remaining := int64(billingPeriodDays) - daysUsed
	if remaining <= 0 {
		return 0 // past the period: refund is zero, never negative
	}

	numerator := int64(s.price) * remaining
	return Money((numerator + billingPeriodDays - 1) / billingPeriodDays) // ceil
}
```

The clock is injected at the edge:

```go
type Clock interface{ Now() time.Time }           // contracts
refund, err := sub.Cancel(i.clock.Now())          // use case passes time as a value
```

Every decision in that function is explicit: integer cents, multiply
before divide (`999×20/30 = 666`, not `999/30×20 = 660`), ceil rounds
the remainder toward the customer, bounds are `[0, price]` with a test
for the 45-days-used case, and the fixed `30` is a named constant whose
limitation is documented (REVIEW.md Issue 16).

## Q4 — Test design for `CancelSubscription`

The interactor depends only on ports, so the whole test runs on
hand-written fakes — no database, no HTTP, no sqlmock (those belong to
adapter tests). This is implemented in
`usecases/cancel_subscription/interactor_test.go`.

**Mock:** `SubscriptionRepository` (returns a reconstituted aggregate;
captures the events passed to `OutboxInsert`), `Committer` (counts
`Apply` calls and mutations; injectable failure), `Clock` (fixed
instant — this is what makes every money assertion exact).
**Deliberately absent:** `BillingClient` — the cancel use case has no
refund dependency; its absence *is* the Q1 answer, enforced by the
compiler.

```
success path
  given  repo returns ACTIVE sub (price 3000¢, started 15 days ago), clock fixed
  assert response: status CANCELLED, refund exactly 1500¢ (not "> 0")
  assert committer: exactly 1 Apply call carrying 2 mutations
         (status update + outbox event — atomicity is asserted, not assumed)

already cancelled
  given  repo returns CANCELLED sub
  assert errors.Is(err, domain.ErrAlreadyCancelled)
  assert STRICT NO-OP: UpdateStatus never called, zero outbox events,
         zero Apply calls — error paths must not half-commit

refund calculation correctness (table, exact cents)
  15/30 days → 1500 | 999¢ 10 days → 666 (multiply-before-divide)
  1000¢ 7 days → 767 (ceil, customer's favour) | 45 days → 0 (clamp, never negative)

outbox event created
  assert exactly one SubscriptionCancelledEvent reached OutboxInsert
  assert payload: id, customer, At == clock time, RefundCents == 1500 —
         the amount is FIXED in the event; "outbox event created" is
         asserted on the event mutation, NOT on any HTTP call happening

(+ failure propagation: repo not-found surfaces wrapped with zero side
 effects asserted; a committer failure surfaces wrapped — the rollback
 itself is asserted at the committer's own tests in repo/committer_test.go)
```

The domain math itself is covered separately by table tests in
`domain/subscription_test.go` (boundaries: day 0, partial day, day 1,
29, 30, 45, clock skew, non-UTC zones) — the use case test asserts
orchestration, not arithmetic.

## Q5 — The business problem behind `resp, _ :=`

```go
resp, _ := s.client.Get("https://api.billing.com/validate/" + req.CustomerID)
```

Ignoring the error (and the status code, and the decode error) collapses
three fundamentally different answers into one boolean:

| What actually happened | What the code concludes |
|---|---|
| provider answered: customer invalid | `Valid == false` → reject |
| provider is **down** / times out | `Valid == false` → reject |
| provider answered garbage / 500 | `Valid == false` → reject |

The business problem: **"the customer is invalid" and "we couldn't
check" become indistinguishable — and both are treated as the
customer's fault.** Concretely:

- **Revenue:** every billing outage becomes a signup outage. During a
  10-minute provider incident, 100% of new subscriptions are rejected —
  silently, with no error rate on *our* dashboards, because no error was
  ever recorded. Customers don't retry; they leave.
- **Trust & support:** valid customers are told they're invalid. That's
  a support storm with no inspectable cause — the system has destroyed
  the evidence by discarding the error.
- **The symmetric danger:** had the zero-value defaulted the other way
  (or a later refactor inverted the check), outages would silently
  *approve* unverified customers — subscriptions billing can't charge,
  or compliance/fraud exposure.
- **No signal for the one decision that matters:** "unknown" is the
  state that demands a policy — retry, queue the signup, degrade
  gracefully, or fail loudly. By erasing it, the code guarantees the
  business never gets to make that call.

Hence the port's contract (`contracts.BillingClient`): `(valid bool,
err error)` where an error means **unknown** — and the create use case
maps it to `ErrCustomerValidationUnavailable`, a different failure than
`domain.ErrInvalidCustomer`, tested as such
(`TestExecute_BillingUnavailable` asserts the two are *not* the same
error).
