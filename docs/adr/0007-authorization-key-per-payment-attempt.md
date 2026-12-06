---
status: accepted
---

# The card authorization key is the session plus its payment attempt

Picked by Claude on Denton's delegation ("pickforme"), confirmed by Denton, 2026-12-04.

Amended by ADR 0023: the acquirer does not store a token refusal (the contract stores only 2xx replies); the attempt still rises after one, because the session state table says so.

When a checkout session is paid by card, the shop asks the acquirer to authorize it and sends a dedupe key, so a repeated request doesn't authorize twice. That key used to be the session ID. After a decline, a retry with a new card token sent the same key, and the acquirer returned the stored decline, so a declined session could never be paid even though it stays open.

The key is now `<session id>:<attempt>`. `checkout_sessions` carries a `payment_attempt` counter that goes up after each decline, and after a refused token, because the session state table says so (see the amendment above). `complete` runs under a lock on the session row, so two requests on one session are handled one after the other.

## Considered Options

- **Session ID plus an attempt counter (chosen).** A retry after a decline gets a fresh authorization, and repeats within one attempt still dedupe. Two requests with different `Idempotency-Key`s still can't authorize one session twice: the row lock and the counter both stop it, so safety property P1 doesn't rest on one mechanism.
- **The `complete` request's own `Idempotency-Key`.** No new state, but two clients using different keys could each start an authorization, leaving only the row lock to stop a double charge.

## Consequences

- One more column, and the counter must change in the same transaction that records the decline.
- An approved attempt ends the session. A timeout doesn't count as a decline, so a retry after a timeout reuses the same key and gets the acquirer's stored outcome.
