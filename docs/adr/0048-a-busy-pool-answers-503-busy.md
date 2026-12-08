---
status: accepted
---

# A busy pool answers 503 `busy`

Decided by Denton, 2026-12-07 (sprint 6 approval: 503 `busy` and a 5 second gate wait); the Bag page's answer and where the bound sits were picked by Claude under his delegation, 2026-12-08. Builds on ADR 0023 (complete, the payment intent and the reconciler) and ADR 0021 (idempotency keys).

## Context

Paying a session passes two waits the shop bounds or should bound. The gate lets in half the pool's connections' worth of payment units, and a request waited for a slot with no bound but the request's own context. The payment intent is written on its own connection, and that wait for a connection times out after 10 seconds so a locked session row is always freed. Both ended in the generic 500 `internal_error`, which tells a client the shop is broken and gives no sign that the same request may simply be sent again.

Neither wait has changed anything when it gives up. A timed-out gate wait ran no query. A timed-out intent write either never got a connection or, at worst, committed a pending row the client cannot see; the claim's transaction rolls back either way, so nothing is stored under the key. A retry with the same `Idempotency-Key` runs the payment from the start, and a pending row it finds is resolved under its own key (ADR 0023). A busy pool is therefore a retry, not a fault.

## Decision

- **A typed error.** `orders.ErrBusy` means the shop ran out of room for the payment before it changed anything. The intent write's timeout and the gate wait's timeout both return it. The caller's own cancel or deadline is passed through as it is, because that is not the shop being busy.
- **A bound on the gate wait.** `Pay`, the step the complete route and the Bag page share, waits at most 5 seconds (`gateWait`) for a slot. The reconciler and Ship still wait on their own contexts.
- **The answer.** The complete route answers 503 with code `busy` and `Retry-After: 1`, stores nothing, and logs at warning level. The Bag page shows the bag again with a 503, `Retry-After: 1` and a sentence that says the shop is busy. It does not promise the card was not charged: an intent write that timed out after its row committed leaves a pending payment, which the reconciler or the retry resolves.
- Every other failure on these routes stays a 500.

## Considered Options

- **Keep the 500.** Rejected: a client cannot tell a retryable wait from a real fault, so a well-behaved agent gives up on a payment that would succeed a second later.
- **429 instead of 503.** Rejected: 429 says this caller sent too much, but the pool is shared and the caller may have sent one request. 503 with `Retry-After` is the existing answer for a wait the client can repeat (`acquirer_unavailable`).
- **Reuse the code `acquirer_unavailable`.** Rejected: the acquirer was never called, and an operator reading the code would look in the wrong place.
- **Bound `Admit` itself.** Rejected for now: Ship also calls it, and a bound there needs its own answer on the admin route. Ship stays as it was.

## Consequences

- Under load a payer can see 503 `busy` after about 5 seconds at the gate, or 10 seconds at the intent write, instead of a 500. The same key then succeeds once the load passes.
- Tests that fill the gate or hold the pool's connections now expect 503 `busy`.
- The warning log is the operator's signal that the pool is too small for the load.
