# Code Review — Subscription Service (junior submission)

Issues are grouped by category, each tied to specific code in the
listing. Severity: **CRITICAL** (money, data or availability is at
risk, or the core architecture is violated) / **WARNING** (works today,
hurts tomorrow).

---

## Issue 1: The code does not compile
- Category: Correctness
- Severity: CRITICAL
- Problem: `errors.New` is used (`CreateSubscription`, `CancelSubscription`)
  but `errors` is never imported; same for `uuid` (`uuid.New()`) and
  `bytes` (`bytes.NewReader`). `CreateRequest` is referenced but defined
  nowhere.
- Why it matters: this code was never built, let alone tested — which
  reframes the whole review: nothing below has ever been executed. A
  submission that doesn't pass `go build` signals a broken team process
  (no CI, no pre-commit check), not just a coding slip.

---

## Layer Violations

## Issue 2: HTTP calls to the billing API live inside the service
- Category: Layer Violation
- Severity: CRITICAL
- Problem: `s.client.Get("https://api.billing.com/validate/" + req.CustomerID)`
  and `s.client.Post("https://api.billing.com/refund", ...)` are executed
  directly in business flow. The URL is hardcoded; the wire format is
  assembled inline.
- Why it matters: the business layer is welded to one concrete provider,
  one URL and one transport. There is no seam to swap, stub or retry the
  call; config changes require code changes; the service cannot be unit
  tested. External I/O belongs behind a port (`contracts.BillingClient`)
  implemented in an adapter.

## Issue 3: Raw SQL and schema knowledge inside the service
- Category: Layer Violation
- Severity: CRITICAL
- Problem: `ExecContext("INSERT INTO subscriptions VALUES (...)")` and
  `QueryRowContext("SELECT * FROM subscriptions ...")` sit next to
  business rules. The service knows table names, column order, and SQL
  dialect.
- Why it matters: persistence details and business logic now change for
  the same reason — any schema migration walks through business code.
  Loading and saving belong to a repository behind an interface; the
  business layer should see aggregates, not rows.

## Issue 4: External wire format decoded in business flow
- Category: Layer Violation
- Severity: WARNING
- Problem: `json.NewDecoder(resp.Body).Decode(&result)` with an inline
  anonymous struct parses the billing provider's response shape inside
  `CreateSubscription`.
- Why it matters: when the provider renames a field, business code
  changes. The provider's JSON is an adapter concern; the use case should
  receive a typed answer (`valid bool, err error`) from the port.

## Issue 5: No dependency inversion — service owns concrete infrastructure
- Category: Layer Violation
- Severity: CRITICAL
- Problem: `SubscriptionService` holds `db *sql.DB` and
  `client *http.Client` — concrete types, constructed who-knows-where,
  with no interfaces in between.
- Why it matters: dependencies point outwards, the exact opposite of the
  dependency rule. Every consumer of the service transitively depends on
  `database/sql` and `net/http`. Nothing can be substituted — not in
  tests, not when the storage or provider changes.

---

## Domain Purity

## Issue 6: Anemic domain model — a struct of public fields, zero behaviour
- Category: Domain Purity
- Severity: CRITICAL
- Problem: `Subscription` exposes every field (`ID`, `Price`, `Status`,
  ...) and has no methods. All rules live in the service; any code can
  write `sub.Status = "whatever"` or `sub.Price = -5`.
- Why it matters: invariants cannot be enforced anywhere. The aggregate
  must own its state: private fields, behaviour methods (`Cancel()`), a
  constructor that cannot produce an invalid subscription, and change
  tracking (recorded domain events) so persistence can commit exactly
  what changed.

## Issue 7: The "already cancelled" invariant is enforced outside the aggregate
- Category: Domain Purity
- Severity: CRITICAL
- Problem: `if sub.Status == "CANCELLED"` lives in
  `CancelSubscription` — in the service, not in the domain object.
- Why it matters: a rule enforced in one caller is a rule every other
  caller can forget. Tomorrow's bulk-cancel job or admin endpoint will
  double-cancel (and, combined with Issues 13 and 21, double-refund).
  The check belongs inside `Subscription.Cancel()`, which returns a
  domain error — then no path around it exists.

## Issue 8: Status is magic strings
- Category: Domain Purity
- Severity: WARNING
- Problem: `"ACTIVE"` / `"CANCELLED"` are raw literals compared and
  assigned in several places. There is no `Status` type and no notion of
  allowed transitions.
- Why it matters: `"CANCELED"` (one L) compiles and silently never
  matches. With a typed status + constants, the compiler and `go vet`
  work for you; transition rules get a single home inside the aggregate
  instead of scattered string comparisons.

## Issue 9: Domain logic reads the wall clock
- Category: Domain Purity
- Severity: WARNING
- Problem: `time.Now()` (start date) and `time.Since(sub.StartDate)`
  (refund math) are called inside business operations.
- Why it matters: "what refund is due" becomes a function of *when the
  process happens to run*. The same cancellation computes a different
  amount every second, cannot be reproduced after an incident, and
  cannot be tested exactly (see Q3/Q4). Time must be injected (Clock)
  and passed into domain methods as a value.

## Issue 10: State changes produce no domain events
- Category: Domain Purity
- Severity: WARNING
- Problem: creation and cancellation mutate rows and imperatively fire
  side effects; nothing records *that a business fact happened*.
- Why it matters: downstream reactions (refund delivery, notifications,
  analytics) have to be hardwired into the same function — which is
  exactly how the inline, fire-and-forget refund call came to exist. An
  aggregate that records `SubscriptionCancelledEvent` enables the outbox
  pattern: the fact is persisted atomically with the state, and
  consumers react reliably, later.

---

## Error Handling

## Issue 11: Every error on the validation path is discarded
- Category: Error Handling
- Severity: CRITICAL
- Problem: `resp, _ := s.client.Get(...)` ignores the transport error —
  on failure `resp` is `nil` and `defer resp.Body.Close()` panics.
  The decode error is ignored too: on a 500, an empty body or garbage,
  `result.Valid` is just the zero value `false`. No status code check
  exists at all.
- Why it matters: beyond the crash, the code cannot distinguish "the
  customer is invalid" from "the validation service is down" — the two
  most different answers a business can receive. Every billing hiccup
  rejects every customer at signup (lost revenue, support storm), and
  nobody can tell afterwards why customers were rejected. (Q5 expands
  on this.)

## Issue 12: Cancelling a nonexistent subscription "succeeds" end to end
- Category: Error Handling
- Severity: CRITICAL
- Problem: `row.Scan(...)` ignores its error. For an unknown `subID`,
  `sql.ErrNoRows` is swallowed and `sub` stays zero-valued:
  `Status == ""` passes the cancelled check, `Price == 0`,
  `StartDate` is year 1. The code then computes a "refund" from garbage,
  POSTs it to the billing API, and runs an UPDATE that matches zero rows
  — which in Go is **not** an error, and `RowsAffected` is never checked.
- Why it matters: a typo'd subscription id returns success to the
  caller, sends a bogus request to an external money-moving API, and
  changes nothing in the database. Silent success on invalid input is
  the most expensive kind of bug to find in production.

## Issue 13: The refund call is fire-and-forget
- Category: Error Handling
- Severity: CRITICAL
- Problem: `s.client.Post("https://api.billing.com/refund", ...)` —
  both return values are discarded. A timeout, a 500, a rejected request:
  all invisible.
- Why it matters: the subscription is then marked CANCELLED regardless.
  The customer was promised money back; the system has no record that
  the promise wasn't kept — no error, no retry, no alert. A refund is a
  financial obligation: it must be persisted durably (outbox) and
  delivered with retries, or not promised at all.

---

## Money Handling

## Issue 14: Money is float64
- Category: Money Handling
- Severity: CRITICAL
- Problem: `Price float64`, and the refund is computed in floating
  point: `sub.Price * (30 - daysUsed) / 30`.
- Why it matters: binary floats cannot represent most decimal amounts
  (`0.1+0.2 != 0.3`); every multiplication accumulates representation
  error, equality comparisons are unreliable, and at volume the cents
  drift becomes real money and failed reconciliations. Money must be
  integer minor units (`int64` cents) through every layer, including the
  JSON sent to the billing API.

## Issue 15: The refund can be negative — cancellation can charge the customer
- Category: Money Handling
- Severity: CRITICAL
- Problem: `(30 - daysUsed)` goes negative once the subscription is
  older than 30 days (`daysUsed = 45` → refund `= -0.5 × price`), and
  the result is sent to the refund API unchecked.
- Why it matters: depending on how the provider interprets a negative
  amount, cancelling an old subscription either errors — or **debits**
  the customer. The amount must be clamped to `[0, price]`, with an
  explicit test for the "past the period" case. That this survives in a
  two-function listing shows no one asked "what are the bounds of this
  value?".

## Issue 16: The billing period model is wrong: hardcoded 30, fractional days, no rounding policy
- Category: Money Handling
- Severity: WARNING
- Problem: the period length is the literal `30` (twice), `daysUsed` is
  fractional (`Hours()/24`), and nobody decided how to round the result.
- Why it matters: months are 28–31 days and plans aren't always monthly,
  so the pro-rata base is simply wrong for most periods; fractional days
  make the amount change second by second; and the implicit float
  rounding is a business decision nobody made (who gets the remainder —
  the company or the customer?). The period belongs to the plan; the
  rounding direction must be explicit, deterministic, and decided with
  finance.

## Issue 17: The price is trusted from the client request
- Category: Money Handling
- Severity: CRITICAL
- Problem: `CreateSubscription` copies `req.Price` straight into the new
  subscription. The price arrives as caller input instead of being a
  property of the plan.
- Why it matters: any caller can subscribe to any plan at any price —
  a premium plan for one cent is a single crafted request away. The
  price must be resolved server-side from `PlanID`; at most the request
  may carry the price the customer *saw*, to detect mid-flight plan
  changes. (Plan management sits outside this bounded context, so the
  redesign documents this rule at the `Request` type rather than
  implementing a plan lookup.)

---

## Testability

## Issue 18: The service cannot be unit tested at all
- Category: Testability
- Severity: CRITICAL
- Problem: dependencies are concrete (`*sql.DB`, `*http.Client` with
  hardcoded URLs), so exercising `CancelSubscription` requires a real
  database and the real `api.billing.com`.
- Why it matters: the Q4 test ("success, already cancelled, refund
  correctness, outbox event") is unwritable against this design — which
  is the point: testability isn't sprinkled on afterwards, it falls out
  of depending on ports (`Repository`, `BillingClient`, `Committer`)
  that a test can fake in five lines.

## Issue 19: Hidden nondeterminism — time and ids are created inline
- Category: Testability
- Severity: WARNING
- Problem: `time.Now()`, `time.Since(...)` and `uuid.New()` are called
  inside the methods under test.
- Why it matters: no exact assertion can ever be written — not for the
  refund amount (changes with the clock), not for the id (random every
  run). Tests degrade into `assert refund > 0` smoke checks that pass
  while the math is wrong. A `Clock` and an `IDGenerator` port make
  every value in the test exact.

---

## Data Consistency

## Issue 20: Refund is sent before the state change, with no transaction
- Category: Data Consistency
- Severity: CRITICAL
- Problem: order of operations in `CancelSubscription`: ① POST /refund
  (external, irreversible), ② UPDATE status (local). No transaction ties
  them; a crash or error between ① and ② pays the refund and leaves the
  subscription ACTIVE — ready to be cancelled (and refunded) again.
- Why it matters: no reordering fixes this — an HTTP call can never be
  part of a DB transaction, in either order one side can succeed alone.
  The correct shape is: commit the state change + a
  `SubscriptionCancelledEvent` outbox row in **one transaction**, and
  deliver the refund asynchronously from the outbox with retries
  (ANSWERS.md Q1/Q2).

## Issue 21: Nothing is idempotent
- Category: Data Consistency
- Severity: CRITICAL
- Problem: a retried create (client retry, proxy timeout, double click)
  inserts a second subscription under a fresh `uuid.New()`. A retried
  refund POSTs again — and because the amount is recomputed from
  `time.Since` at call time, each attempt sends a *different* sum.
- Why it matters: duplicate financial operations with non-matching
  amounts are the worst case for reconciliation — they're both wrong
  *and* hard to detect. Refunds need an idempotency key (derived from
  the subscription id) and an amount fixed once, at cancellation time;
  creation needs a client-supplied idempotency token or a uniqueness
  rule.

## Issue 22: Validation is check-then-act with no guarantees (TOCTOU)
- Category: Data Consistency
- Severity: WARNING
- Problem: the customer is validated at T1 over HTTP, the INSERT runs at
  T2; nothing ties the two moments together.
- Why it matters: a customer blocked between T1 and T2 still gets an
  ACTIVE subscription that billing will fail to charge (or shouldn't
  charge — compliance). Within this bounded context the practical answer
  is to acknowledge the window and keep validation close to commit;
  fully closing it needs provider support (reserve/confirm), which is a
  trade-off to document, not silently ignore.

## Issue 23: Fragile SQL — `SELECT *` with positional Scan, `INSERT` without columns
- Category: Data Consistency
- Severity: WARNING
- Problem: `SELECT * FROM subscriptions` is scanned positionally into
  six variables; the INSERT lists no column names either. Both bind to
  the *current* column order of the table.
- Why it matters: the first `ALTER TABLE ... ADD COLUMN` (or a reordered
  migration on a fresh environment) shifts values into the wrong fields —
  price into status, status into dates — either a loud crash or, worse, a
  quiet data corruption. Explicit column lists cost nothing and remove
  the failure mode entirely.

## Issue 24: No timeout on the HTTP client
- Category: Data Consistency
- Severity: WARNING
- Problem: `http.Client` is used as-is; neither the client nor the
  requests carry a deadline (the `ctx` parameter exists but is never
  attached to the outgoing HTTP requests).
- Why it matters: when the billing API hangs, every create/cancel in
  flight hangs with it, holding connections and goroutines until the
  caller gives up — a provider slowdown becomes *our* outage. External
  calls need a bounded timeout and context propagation.

---

## Summary

| Category | Count | Critical |
|---|---|---|
| Correctness | 1 | 1 |
| Layer Violations | 4 | 3 |
| Domain Purity | 5 | 2 |
| Error Handling | 3 | 3 |
| Money Handling | 4 | 3 |
| Testability | 2 | 1 |
| Data Consistency | 5 | 2 |
| **Total** | **24** | **15** |

How the redesign in this repository responds:

- aggregate with private fields, guarded invariants and recorded events
  (6–10);
- ports + adapters with typed failures — provider outage is
  distinguishable from "customer invalid" (2–5, 11);
- `ErrSubscriptionNotFound` on load, optimistic locking with a
  `RowsAffected` check — no silent success on missing rows (12);
- mutations + committer: the state change and its outbox event commit in
  one transaction (13, 20);
- int64 cents with clamped, explicitly rounded pro-rata math and a named
  period constant (14–16);
- interfaces + injected clock and id generation make the Q4 tests
  writable and exact (18, 19);
- refund idempotency key, amount fixed at cancellation time (21, refund
  half);
- explicit column lists and an enforced HTTP timeout (23, 24);
- CI gates gofmt / vet / build / race-enabled tests (1).

Identified but deliberately **not** implemented here, documented at
their seams: create-path idempotency (21, create half — the token
source and uniqueness rule are product decisions), server-side price
resolution (17 — belongs to plan management), and closing the TOCTOU
window fully (22 — needs provider-side reserve/confirm support).
