---
status: accepted
---

# Checkout session storage and expiry

Picked by Claude on 2026-12-05 during the sprint run Denton delegated.

A checkout session needs durable storage, a 15-minute life, prices copied from the catalog so a later catalog change cannot alter it (P5), and the fields the payment task will need (an attempt counter and a version). This ADR records how the table, the IDs, the state machine and the expiry are built.

## Decision

**Table.** `checkout_sessions` holds `id`, `status`, `currency`, `line_items` (jsonb), `messages` (jsonb), `total_minor`, `merchant_id`, `payment_provider`, `payment_attempt`, `expires_at`, `order_id`, `version`, `created_at` and `updated_at`. `payment_attempt` and `version` start at 1; the payment task needs both. `version` rises on every change. A check constraint limits `status` to the four states and `currency` to `usd`.

**IDs.** `cs_` and a UUIDv7 as 32 hex digits, made in Go (`uuid.NewV7`) and checked by a table constraint and a pattern in `internal/checkout`. The ID is text so the prefix is part of the key. A request with a malformed ID is `not_found`, the same as an unknown one, and never reaches the database.

**Copy, never read back.** `line_items` holds each line's product ID, name, unit price in cents and quantity as copied from the catalog when the session was created or last updated. The product lookup happens on the session's own transaction. A later catalog change does not alter the session (P5).

**Pure state machine.** `checkout.Next(from, event)` is a table over the states and events and has no I/O, so its table test runs without Docker. Events: `items_ready`, `items_not_ready`, `approve`, `decline`, `cancel`. A session that is completed, canceled or expired accepts no new items (`ErrNotOpen`); canceling a completed one is `ErrNotCancelable`; canceling a canceled one is not an error.

**Expiry at read time.** A session expires 15 minutes after its last change (create and update restart it; read and cancel do not). `checkout.EffectiveStatus(stored, expiresAt, now)` is the one function that decides: a session that is not completed and has reached `expires_at` reads `canceled`. The row is not rewritten and there is no background sweeper. The payment task must call the same function under the row lock before it charges. Update and cancel take the row lock (`select ... for update`) first.

**Clock.** `internal/clock` has the `Clock` interface, a system clock that returns UTC truncated to the microsecond Postgres stores, and a settable fake for tests. Truncating means a replayed reply and a later read show the same timestamps as the first reply.

**Limits.** At most 20 lines of at most 100 units each, so a total stays far below the acquirer's 999999999999 maximum. Money is `int64` cents.

**Auth.** `SHOP3_API_KEYS` is a comma-separated list. Empty means open. Otherwise `Authorization: Bearer <key>` must match one, compared in constant time on SHA-256 hashes without an early exit. The configuration's print forms and log value never show the keys.

**Merchant.** `SHOP3_MERCHANT_ID` (default `SHOP30000000001`; at most 15 characters, no leading or trailing space, as the acquirer contract requires) and `SHOP3_ACQUIRER` (`mock` by default, or `network-sim`) are copied into each new session as `merchant_id` and `payment_provider`.

## Considered Options

- **A sweeper that marks expired sessions.** A second moving part and a window in which a read and the row disagree. Rejected for read-time expiry.
- **Rewriting the row when a read finds it expired.** Makes GET a write. Rejected.
- **UUID primary keys with the prefix added on output.** Every lookup would convert. Rejected for text IDs.
- **A separate `line_items` table.** The lines are only ever read and replaced as a whole and must not follow the catalog. Rejected for jsonb.

## Consequences

- A session's rows in `checkout_sessions` can show `ready_for_payment` while the API says `canceled`. Reports on the table must apply `EffectiveStatus`.
- The orders task adds the `orders` table and sets `order_id`.
- Changing the 15-minute window is the constant `checkout.SessionTTL`.
