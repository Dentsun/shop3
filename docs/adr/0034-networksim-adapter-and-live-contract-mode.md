---
status: accepted
---

# The `network-sim` adapter is the existing HTTP client, and the contract suite gets a live mode

Picked by the implementer of sprint 2 task S3.1 (2026-12-06), because the task left the card format, the choice of live tests and the wiring open. ADR 0030 fixed the done-when; this one fixes how it is met.

## Context

`acquirer.NewHTTP` already speaks the whole contract over HTTP to the in-process mock, so a second client for `network-sim` would repeat it. The acquirer contract suite in `test/contracts` drives the mock through the shop's router and checks every request and reply against the contract with `kin-openapi`. ADR 0030 wants the same suite to run against a running Drizzle stack, and one card checkout to pass there. A funded card comes from Drizzle's `drizzlectl`, so the suite needs a way to be given one.

## Decision

- **No second client.** With `SHOP3_ACQUIRER=network-sim` the shop builds `acquirer.NewHTTP("network-sim", SHOP3_ACQUIRER_URL, SHOP3_ACQUIRER_API_KEY, &http.Client{})`, builds no mock and mounts no `/mock-acquirer`. The base URL stops before `/v1/acquirer`. `SHOP3_ACQUIRER_URL` is required then, must be http or https with a host and no credentials, query or fragment, and is never printed. For the mock it is ignored. The 10-second deadline and `traceparent` come from the code that was already there.
- **No retry inside the client.** A 503 from `network-sim` becomes `acquirer_unavailable`, and the pending payment plus the reconciler resend it under the same key (ADR 0023). The cap on a capture or refund that keeps failing is ADR 0032's.
- **Live mode.** `SHOP3_ACQUIRER_CONTRACT_URL` is `network-sim`'s base URL. Set, the tests named `TestLiveAcquirer_*` and `TestNetworksim_CheckoutApproved` run against it; unset, they skip, so `make test-int` passes with no Drizzle running. The live `rig` is the mock's rig with its handler swapped for a reverse proxy to that URL, with no mount prefix, so the same validator checks every request and reply.
- **Which calls run live.** Only the ones that do not depend on the mock's seeded cards or its fake clock: a token, an authorization and its replay, a spent token, a capture and a refund under one key, a reversal, and the refusals (unknown lifecycle, wrong key). The mock's card table and clock tests stay in process.
- **The card.** `SHOP3_LIVE_CARD` is `PAN:YYMM`, one variable, the form `drizzlectl card issue` prints its number and expiry in. `scripts/live-card.sh` makes one (sign up, issue, fund) and prints only that string. The merchant key is `SHOP3_ACQUIRER_API_KEY`, defaulting to `network-sim`'s public development key for `SHOP30000000001`.
- **Run-unique keys.** `network-sim` remembers idempotency keys, so a second run with the same keys and other bodies would answer 409. The live rig adds a per-run nonce to every key it makes.
- **A fresh card is slow to be known.** A card reaches the issuer's policy service through Kafka, so its first taps can be declined with `14`. The first live test taps until another answer comes (two minutes at most) and reverses an approval, once per run.
- **The copy of the contract** is re-copied from Drizzle's `sims/network-sim/api/acquirer.openapi.yaml` at the start of the task. Two `traceparent` description lines had changed.

## Considered Options

- **A `networksim` package with its own client.** Rejected: it would be a second copy of the request, error and trace code, and ADR 0027 says to share it.
- **Retrying a 503 inside the client.** Rejected: the reconciler already resends under the same key, and a second loop inside a 10-second deadline would hide outages from the order's retry count.
- **A card number and expiry as two variables.** Rejected: they travel together and come out of one command.
- **The test creates its own card by calling Drizzle's accounts API.** Rejected: it would tie the shop's tests to Drizzle's sign-up and funding routes; the card is an input, as the task says.
- **Run every contract test live.** Rejected: the mock's card table, token-expiry and fake-clock tests have no counterpart in `network-sim`.

## Consequences

- `make test-int` with `SHOP3_ACQUIRER_CONTRACT_URL` and `SHOP3_LIVE_CARD` set is the live check; without them nothing about it runs.
- Each live run leaves one 35.00 hold on the card (the checkout test's authorization, which nothing captures), so the 1000.00 that `live-card.sh` funds covers about 25 runs. The other tests reverse what they authorize, or capture and refund it.
- The live tests change `network-sim`'s state (lifecycles, a capture and a refund on its open business date). They are meant for a throwaway stack.
- The compose file does not pass `SHOP3_ACQUIRER_URL` through, so the shop container in `make up` still runs the mock; a combined stack sets it itself.

## Revisit when

- A scenario needs a decline from `network-sim` in the live suite: it would need a second card with a known decline rule.
- A 404 or a 503 from `network-sim` turns out to need handling inside the adapter after all (ADR 0030's revisit list).
