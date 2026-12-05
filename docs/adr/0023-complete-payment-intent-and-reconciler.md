---
status: accepted
---

# Complete, the payment intent and the reconciler

Picked by Claude on 2026-12-05 during the sprint run Denton delegated.

`complete` is the one route that moves money, and it must never charge a session twice, even when requests repeat, arrive together, or the shop dies between two steps. Four rules pull against each other: the idempotency key and its reply must commit with the change (ADR 0021); a payment intent must be on disk before the acquirer is called, so a crash can be finished (P6); the session row stays locked for the whole call, so two requests cannot both pay; and a request that holds a database connection while it waits on the acquirer must not starve the pool. This ADR records how they fit together.

## Decision

**One claim transaction, one extra connection.** `complete` runs inside `idempotency.Run`, on its one claim transaction `tx`. In order: read the session under `for update` and take its status from `checkout.EffectiveStatus` (anything but `ready_for_payment` is 409 with the session, with no payment row and no acquirer call); read the `payments` row keyed `<session id>:<payment_attempt>` on `tx`; if there is none, insert the intent row (`pending`, the session total, the token) on a separate pool connection, with `on conflict do nothing`, so it commits before the call; call `Authorize` with a 10 second deadline; apply the answer on `tx`. The claim, the session, the payment and the order commit together. The session row is read once, so the expiry decision and the readiness decision are the same reading of the clock. `payments.session_id` has no foreign key to `checkout_sessions`: the intent insert on the second connection would wait for `FOR KEY SHARE` against our own `for update` lock and hang.

**A gate keeps the pool alive.** A payment needs two connections at once (the claim transaction, and the mock's own transaction when the mock is the acquirer) and a third for a moment (the intent write). A semaphore of `max(1, MaxConns / 2)` slots, taken before `Run` and released after it, makes exhaustion impossible. Ship and each reconciler unit take a slot too. Options not picked: a separate pool for the mock (two pools to size and a second set of settings for something that is not a second database), and calling the mock over loopback HTTP (it needs the listener, and the reconciler could not run before it is up).

**The mock is called in process.** `internal/acquirer` has one HTTP client, `NewHTTP`, for the contract, and `InProcess`, an `http.RoundTripper` that hands each request to the mock's handler with the request's context. `main` builds the mock adapter from the same handler that stays mounted at `/mock-acquirer` for payers. The `network-sim` adapter will be the same client with a real URL; until it exists, `SHOP3_ACQUIRER=network-sim` stops the shop at start with a clear error. The client turns a transport error, a deadline, a 5xx, `acquirer_unavailable` and `rate_limited` into `*Error` with code `acquirer_unavailable` and a generic message, and every other contract error into an `*Error` carrying only the contract's code, so no URL, body or key can reach a log. It sends `traceparent`.

**A decline is not a timeout.** Code 91 is a 200 reply the acquirer stores under the key, so repeating the key replays 91 forever. Any decline, 91 included, closes its payment (`declined`) and raises `payment_attempt` and `version` in the same transaction, so the next try has a new key. A transport failure is different: nothing is known, so the shop answers 503 `acquirer_unavailable` with `Retry-After: 1`, stores nothing, leaves the attempt alone and leaves the `pending` row, and a repeat of the request reuses the key. A refused token (`422 token_rejected`) closes the payment as `rejected`, raises the attempt and answers 200. Any other acquirer error is a misconfiguration: the shop logs its code, answers 500, and the row stays `pending`.

**The token lives only while the outcome is unknown.** `payments.payment_token` is set when the intent is written and cleared (a check constraint enforces it) when the payment is resolved. The acquirer fingerprints the whole request body, so a repeat must send the same token, and the reconciler has no request to take it from. A pending payment is always resolved with its own stored token and amount, whatever token the new request carries, and the reply reports that outcome. If an approval no longer fits (the session was canceled or expired since a crash, or its items changed after a 503 so the total no longer equals the amount authorized), the shop calls `Reverse`, marks the payment `reversed`, makes no order, raises the attempt and answers like a refused token.

**The request fingerprint is a keyed hash.** ADR 0021 forbids hashing a payment token with a fast bare hash. The fingerprint of a `complete` request is HMAC-SHA256 over the handler ID and the token, under a key derived from `SHOP3_ACQUIRER_API_KEY`. The same key with another token is 422.

**The reconciler** (`internal/orders`) runs once at start and then every 5 seconds. Each pass finishes every `pending` card payment (take a slot, begin a transaction, lock its session, read the payment again and skip it if a request finished it meanwhile, then resolve it exactly as `complete` does through one shared function) and ships every `paid` goods order older than `SHOP3_SHIP_DELAY` (lock the order, capture with the order ID as the key, mark it `shipped`). One unit is one transaction, an error in a unit never stops the rest, and an unreachable acquirer is a warning and a retry on the next pass. Five seconds, not thirty: with a 10 second ship delay a 30 second tick would make shipping take up to 40. `main` stops the reconciler and waits for it before it closes the pool.

**Orders.** An approved payment inserts the order (`ord_` and a UUIDv7 in hex, kind `goods`, the session's items and total copied in, status `paid`, the lifecycle ID and approval code) and completes the session in the same transaction (P5). `POST /v1/orders/{id}/ship` needs `SHOP3_ADMIN_KEY` (empty means every call is 401) and an `Idempotency-Key` like every POST, claimed with caller `admin`; a duplicate, or twenty at once, captures once, because the capture is keyed by the order ID. `GET /v1/orders/{id}` is public, as order IDs are unguessable. A retry of a finished `complete` with a new key is 409 with the completed session, and so is a retry with the old key after the reconciler finished the payment, since the 503 was never stored.

**`SHOP3_PUBLIC_URL`** (default `http://localhost:8082`, http or https, trailing slash removed) is the shop's own address as a payer sees it; an order's `permalink_url` is that address plus `/v1/orders/<id>`. The MCP task reuses it.

**Correction to ADR 0007.** ADR 0007 says the acquirer stores a token refusal under the key, so a retry after one needs a new attempt. The contract stores only 2xx replies, and a refusal is a 422, so the acquirer stores nothing for it. The attempt still rises after a refused token, because the session state table says so and the refused token is spent, but the reason is the state table, not the acquirer's storage.

## Considered Options

- **Write the intent inside the claim transaction.** Simpler, but a 503 rolls it back, and a crash then leaves a charge with no record to finish it. Rejected: it defeats P6.
- **Keep the token in `idempotency`, not `payments`.** The stored reply only exists after a success. Rejected: the reconciler needs the token exactly when there is no reply.
- **Make a timeout a decline.** Burns the token and the attempt for a charge that may have been approved. Rejected.
- **Let the reconciler tick every 30 seconds.** Matches the first sketch but stretches shipping. Rejected.

## Consequences

- A pending payment can hold a plaintext token for as long as the acquirer is unreachable; the reconciler and the next request both clear it. The token is also bound to one session, one merchant and a few minutes, and is single use.
- Concurrent payments are capped at half the pool. With the default pool that is generous; with a tiny pool payments queue instead of failing.
- The reconciler adds one process-wide loop; two shop processes on one database would each run it, and the row locks and keys make that safe but wasteful.
- Rows in `payments` and `idempotency` are never swept (a later task if they grow).
