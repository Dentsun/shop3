---
status: accepted
---

# Refunds: the refunding intent, one money call, and how retries are counted

Settled in the task brief for sprint 2 task S3.2 (2026-12-06) and confirmed by the lead. ADR 0030 fixed the cap (10 failed reconciler attempts, then `capture_failed` or `refund_failed`); this one fixes how a refund is recorded and sent, what Ship refuses, and how the attempts are counted.

## Context

`POST /v1/orders/{id}/refund` gives the money back for a goods order. Before the order is captured that is a reversal; after, a refund. Like the payment (ADR 0023), the refund must leave an intent that commits before the acquirer is called, so the reconciler can finish it after a 503 or a crash. Three things make that harder than for the payment:

- The claim's transaction locks the order row (`LockOrder ... for update`), so an intent written on a second connection after the lock would wait on its own lock.
- A crash between a successful capture and `MarkOrderShipped` leaves the order `paid` with the money captured. The acquirer refuses a reversal of a captured authorization (409 `invalid_state`) and a refund of one that was never captured.
- A refund and the reconciler's ship can race for the same `paid` order. Whichever wins, there must be exactly one money movement.

The reconciler also needs a count of failed attempts that survives the rollback of the unit that failed, and a restart.

## Decision

1. **Claim first, then the intent on its own connection, then the lock.** Inside the claim, `Refund` first runs one conditional update on the pool (not on the claim's transaction): a goods order that is `paid` or `shipped` becomes `refunding` and its failure count resets to 0. It is bounded by the acquirer timeout, like the payment intent. Only then does the claim's transaction lock the row. It has not touched the row before, so the update never waits on a lock of its own. This is a second recorded exception to "every query under the claim uses its transaction" (`idempotency.Store.Run`).
2. **The row picks the call.** In `refunding`, an order with no capture ID gets `Reverse`; one with a capture ID gets `Refund` of its full `total_minor`. Both are keyed by the order ID. The route and the reconciler run the same function, and the request never chooses.
3. **Crash window.** If the reversal answers 409 `invalid_state`, a ship captured and crashed before it marked the order. The same unit replays that exact capture (same lifecycle, `total_minor`, final, the order ID as key), which the acquirer answers from its stored reply without moving money. It then refunds and marks the order `refunded` with the recovered capture ID. "Never both a reversal and a refund" means never two money movements: the refused reversal moved nothing. If the replay or the refund fails, it is an ordinary failure and counts toward the cap in the reconciler.
4. **What Ship and Refund refuse.** Ship on a `shipped` goods order still answers 200 with the order unchanged: the outcome holds, and different keys on one order must all succeed. Ship on any other state (`refunding`, `refunded`, `capture_failed`, `refund_failed`) or on any NFT order answers 409. Refund mirrors it: `refunded` is 200 unchanged, `refunding` sends again, and an NFT order or any other state is 409. This changes the earlier NFT ship test, which expected 200 and is now `TestShip_NFTOrder_409`.
5. **One error, one code.** `orders.ErrWrongState` maps to 409 `{"error":"wrong_state","message":"the order is not in a state that allows this"}` on both routes. Being non-2xx, it is never stored.
6. **One counter.** `orders.acquirer_failures` (migration 00008) counts failed reconciler attempts at the step the order is in. The `refunding` intent resets it, so failed captures never count against a refund. The cap is the constant `maxAcquirerFailures = 10`.
7. **Counting survives the rollback.** A failed unit rolls back its transaction first, explicitly, because it holds the order row and the count updates that row. The count then runs on the pool as one statement, conditional on the status the unit expected (`paid` for a capture, `refunding` for a refund), so a lost race matches nothing and counts nothing. The same statement moves the order to the terminal status on the 10th failure and returns the new status; the error-level log line, with the order ID, the status and the acquirer's code only, fires when that status is terminal, so exactly once. Only acquirer failures count (`ErrAcquirerUnavailable` or an acquirer refusal); a database error, a shutdown or the HTTP route's own failure never does. One pass counts an order at most once.

## Considered Options

- **A short transaction that commits `refunding` before the claim.** Rejected: a same-key request with a different body would move the order and then get 422, leaving a money intent with no claim.
- **Write `refunding` on the claim's transaction.** Rejected: a 503 would roll it back, and a crash after the acquirer call would leave a reversed authorization still `paid`, which the reconciler would then capture.
- **End in `refund_failed` at once in the crash window.** Simpler, but the buyer stays charged until an operator acts.
- **Count the crash-window 409 toward the cap.** Rejected: it spends ten attempts on an answer that cannot change, and ends the same way.
- **Ship answers 409 for everything not `paid`, `shipped` included.** Rejected: a second key on a shipped order is a repeat of an outcome that holds, and the concurrent different-keys ship test needs every request to succeed.
- **Count on the unit's transaction.** Rejected: the rollback of the failed unit would undo the count.

## Consequences

- An order can be `refunding` for a while after a 503 or an error; the reconciler sends it again every pass until it is `refunded` or `refund_failed`.
- `capture_failed` and `refund_failed` are final. Nothing in the shop retries or resets them; an operator does that by hand.
- A refund holds the claim's connection plus, at different moments, the intent's or the in-process mock's, which is within the gate's two connections per unit.
- The crash-window recovery trusts that a reversal's 409 `invalid_state` means "already captured". That holds for the mock.
- The down migration maps `capture_failed` back to `paid` and `refund_failed` back to `refunding` before it restores the old status check.

## Revisit when

- `network-sim` answers a reversal with 409 `invalid_state` for a reason other than a capture: the replayed capture would then be a real one.
- Partial refunds, more than one refund per order, or NFT refunds are needed.
- An operator route to retry or void a terminal order is added.
