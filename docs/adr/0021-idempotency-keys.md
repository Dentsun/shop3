---
status: accepted
---

# Idempotency keys

Picked by Claude on 2026-12-05 during the sprint run Denton delegated.

Amended by ADR 0014: the mock acquirer deletes the stored reply of a payment-token request once its token expires.

Amended by ADR 0023: `complete` fingerprints a request with a keyed HMAC of the handler ID and the token instead of the SHA-256 of the raw body, and writes its payment intent on a second pool connection, the one query allowed outside the claim transaction, so the intent commits before the acquirer is called.

Agents retry. A repeated request must not make a second session, and two requests that arrive together must not both run. The rule for the whole shop is that a key and its reply are stored in the same transaction as the change.

## Decision

One table, `idempotency`, with primary key `(caller, route, key)` and the columns `fingerprint`, `status` and `body`. The `internal/idempotency` package is the one helper; later mutating routes call it too.

- **Scope.** `caller` is `open` when `SHOP3_API_KEYS` is empty, otherwise `key:` and the first 16 bytes of the SHA-256 of the bearer key in hex. The key itself is never stored. `route` is the method and the concrete request path (`POST /checkout_sessions/cs_...`), not the route pattern, so the same key and body sent to two sessions is two requests.
- **Claim first.** `Run` begins a transaction and inserts the key with `on conflict do nothing`, then runs the change on that transaction, stores the reply and commits. A concurrent duplicate's insert blocks until the first transaction ends. If the first committed, the duplicate finds the stored row and replays it; if it rolled back, the duplicate's insert succeeds and it runs the change itself. No advisory lock and no polling.
- **Fingerprint.** The SHA-256 of the raw request body. The same key with another fingerprint is 422 `idempotency_conflict`. Bodies that differ only in whitespace or key order count as different. The checkout bodies hold no secret, so a plain hash is enough; the payment route must not fingerprint a payment token with a fast hash.
- **Replies.** Only a 2xx reply is stored. Any other reply, and any error, rolls the transaction back, claim included, so a retry with the same key runs again. A 503 is therefore never stored. The reply is written to the client only after the commit. A replay carries `Idempotent-Replayed: true` and the stored status and body.
- **One connection.** The change function receives the transaction and must run every query on it, product lookups included (`catalog.GetIn`). A second pool connection taken while holding the first can deadlock under load. The tests run twenty concurrent duplicates on a pool of two connections.
- The key is 1 to 255 characters.

## Considered Options

- **A middleware that stores replies after the handler.** The change and the reply would commit separately, so a crash between them repeats the change. Rejected.
- **An advisory lock per key.** Needs a second mechanism for something the unique insert already does. Rejected.
- **A pending marker and a 409 for an in-flight duplicate (what ACP's `idempotency_in_flight` allows).** Pushes polling onto the agent. Rejected: the duplicate waits and gets the real reply.
- **Scope by the route pattern.** The same key on two sessions would collide. Rejected.

## Consequences

- Rows are never deleted. A sweeper (for example, rows older than a day) is a later task if the table grows.
- A change that must also call an outside service (the payment task) cannot hold this transaction open across the call without care; that task decides how to order intent and reply.
- Every mutating route ships a duplicate-request test and a concurrent-request test against this helper.
