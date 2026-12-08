---
status: accepted
---

# The acquirer contract copy is re-synced with Drizzle and Pour's, and the mock's gaps are named

Picked by Claude under Denton's delegation (2026-12-07). Amends ADR 0014's "the mock serves the contract" for the three rules below.

## Context

`internal/api/acquirer.openapi.yaml` is a copy of Drizzle and Pour's `sims/network-sim/api/acquirer.openapi.yaml` (ADR 0014), last copied for the `network-sim` adapter (ADR 0034). Since then Drizzle and Pour's file gained rules for the payment-token call when a browser makes it: an origin check (`403 origin_not_allowed`), a CORS preflight (`OPTIONS`), and a rate limit per client address and merchant. The copy here had none of them, so the two repositories no longer described the same contract.

Nothing in the shop is generated from this file. It is read by the contract tests in `test/contracts`, which check the mock's and `network-sim`'s requests and replies against it.

## Considered Options

- **Copy the file again, byte for byte (chosen).** One contract on both sides. The mock then serves a contract with three rules it does not enforce, which this ADR names.
- **Freeze the copy and record the difference.** No change now, but "both sides speak one contract" stops being true, and each later change in Drizzle and Pour widens the gap.
- **Copy the file and make the mock enforce the origin check, the preflight and the rate limit.** The mock is served from the shop's own origin, so a browser on the Bag page never sends it a cross-origin call, and a rate limit would get in the way of the tests that send one payment twenty times at once. Rejected for now.

## Decision

- The copy is byte-identical to Drizzle and Pour's file. The contract test's messages match Drizzle and Pour's test; the two tests differ only in the path to the file.
- The built-in mock does not enforce the origin check, does not answer the preflight and has no rate limit of its own. It is mounted under `/mock-acquirer` on the shop's own origin, so the Bag page's call to it is same-origin. `network-sim` enforces all three.
- A contract change is made in Drizzle and Pour first and copied here in the same piece of work.

## Consequences

- A page on another origin that posts a card to the mock is not refused by the mock; the browser blocks it from reading the reply, because the mock sends no `Access-Control-*` header. Accepted for a mock that holds only test cards.
- Nothing compares the two files automatically, since they live in two repositories. The copy can drift again; the check is by hand (`diff` against Drizzle and Pour's file) when the adapter or the contract tests are touched.
