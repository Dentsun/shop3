---
status: accepted
---

# The `network-sim` adapter's done-when, and capped reconciler retries

Picked by Claude on Denton's direction (grilling session, 2026-12-05).

Task S3.1 (the `network-sim` adapter) was written to finish when Allowance's `make smoke` passed, which put the shop's task behind another repo's script. Separately, the reconciler resends a capture every 5 seconds until it works. Until Drizzle serves captures, `network-sim` answers 404 to one, so a shop pointed at it would resend forever.

## Decision

- **Done-when.** S3.1 is done when the acquirer contract suite and one card checkout both pass against a running Drizzle stack. The suite runs in a live mode pointed at `network-sim`; the checkout test completes one session and finds its order. `make smoke` stays Allowance's check for the combined setup and is not part of this task. S3.1 starts only after Drizzle ships service images and serves captures and refunds (its first clearing task).
- **Capped retries.** After 10 failed attempts, a capture step ends the order as `capture_failed` and a refund step ends it as `refund_failed`. The failure is logged once at error level, with the order ID and the acquirer's error code and no body, token or key (P4). The attempt count is stored with the order, so a restart does not reset it. A terminal order is never retried by the reconciler; an operator decides what to do.
- **Not capped.** Resolving a `pending` authorization keeps its current rule: it is finished on every tick, because an unknown outcome must be settled (P6).
- **503 is unchanged.** A 503 `acquirer_unavailable` is still never stored as an idempotency reply (ADR 0021, ADR 0023); only the reconciler's attempts count.

## Considered Options

- **Keep the done-when on `make smoke`.** Rejected: it ties this repo's task to another repo's unfinished script, and the smoke check needs this adapter to exist first.
- **No cap.** Rejected: a permanent 404 or a wrong key logs forever and never tells anyone.
- **Back off, no cap.** Rejected: it quiets the log but an order still never reaches a final state.
- **A cap by elapsed time.** Rejected: a restart or a clock change would move it; a count is easier to test.
- **Treat a 404 from `network-sim` as terminal at once.** Rejected: it is the contract's answer for an unknown reference, and the adapter should not guess what a 404 means across Drizzle releases.

## Consequences

- At the current 5-second tick, 10 attempts last about 50 seconds. An acquirer outage longer than that ends the order in a terminal state, and an operator has to resend. This is deliberate for now: a stuck order is visible, and the money is still only authorized.
- Two new order states exist, and the reconciler gains a `refunding` branch beside the existing `paid` one.
- The cap needs a test per step (`capture_failed`, `refund_failed`) and one that proves a terminal order is left alone.
- The live contract mode needs a funded test card from Drizzle's `drizzlectl`, so S3.1 waits on that tool.

## Revisit when

- Outages longer than a minute turn out to be normal: add backoff or make the count a setting.
- Drizzle serves captures and refunds, if a 404 then proves to mean a real fault: it could become terminal at once.
- An operator route to retry or void a terminal order is wanted.
