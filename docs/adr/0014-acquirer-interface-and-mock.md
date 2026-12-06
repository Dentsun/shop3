---
status: accepted
---

# The acquirer interface and the built-in mock

Picked by Claude on 2026-12-05 during the sprint run Denton delegated.

The shop charges cards through an acquirer and must run with nothing else installed. Two acquirers exist: Drizzle and Pour's simulated network (`network-sim`) and a mock built into the shop. Both speak one HTTP contract, so the rest of the shop cannot tell them apart. This ADR records the contract, the Go interface, and how the mock keeps its state and its idempotency.

## Decision

**The contract.** `internal/api/acquirer.openapi.yaml` is a copy of `sims/network-sim/api/acquirer.openapi.yaml` in the `drizzle-and-pour` repository at commit 95a650b. Drizzle and Pour owns it; a later change is made there and copied here. The ADR numbers inside the file (0035, 0038) are that repository's, not this one's. It has five POST operations: `payment_tokens` (called by the payer, no key), then `authorizations`, `reversals`, `captures` and `refunds` (called by the shop with a bearer merchant key). Amounts are `amount_minor` cents, at most 999999999999, and the currency is uppercase (`USD`).

**The interface.** `internal/acquirer` holds the `Acquirer` interface (`Name`, `Authorize`, `Reverse`, `Capture`, `Refund`), its request and result types, and the contract's error codes as an `*Error`. A decline is a result with `Approved` false, never an error; a refused token is an `*Error` with code `token_rejected`. Getting a token is not in the interface, because the payer asks the payment provider for it. No adapter is built here: the task that completes a payment decides how the shop calls the mock, in process or over loopback HTTP, because a call that holds a database connection and a row lock must not wait for a second connection from the same pool.

**The mock.** `internal/acquirer/mock` serves all five operations, the two that `network-sim` will only serve from its later milestone included. `SHOP3_ACQUIRER=mock` mounts it at `/mock-acquirer` (any other value leaves the route out). It serves one merchant, `SHOP3_MERCHANT_ID`, and accepts the bearer key `SHOP3_ACQUIRER_API_KEY`, which has a development default and is never printed or logged.

- **Test cards.** Six Luhn-valid numbers, one per rule: approved (`00`), `51` insufficient funds, `61` over limit, `57` not permitted, `62` restricted, and a timeout. Any other number is `422 invalid_card`. The timeout card answers at once with `200 approved: false`, response code `91`, which is stored under the key like any other reply: it models the issuer not answering and `network-sim` giving up. It is not the shop's own 503 for an acquirer it cannot reach; the payment task decides how the shop treats a `91`.
- **Tokens.** Random, 67 characters, bound to the merchant, the checkout session, a maximum amount, a currency and an expiry between now and five minutes ahead. The table keeps the SHA-256 of the token and the response code the card's rule gives, never the token and never the card number. An authorization locks the token row, refuses it with `422 token_rejected` when it is unknown, spent, expired (at `expires_at` exactly), for another session, in another currency or over its maximum, and otherwise spends it, whatever the card then says. A refusal changes nothing, so the token still works afterwards.
- **State.** `mock_tokens` and `mock_authorizations`. An authorization is approved, declined, timed out or reversed, and counts what has been captured and refunded. Capture and refund only count: the mock queues no clearing file. A capture needs an approved authorization, may not pass its amount (`422 amount_exceeds_limit`), and a final capture closes it. A reversal always answers `00`, except after a capture (`409 invalid_state`). A refund needs a capture and may not pass what was captured. A lifecycle ID is the clock's UTC date plus a seven-digit sequence.
- **Idempotency** reuses `internal/idempotency` (ADR 0021) with the contract's rules, which differ from the checkout routes. The caller is the merchant, the route is the operation, so a key on another operation is unrelated. Authentication, the key header, body validation, the merchant match and the card check all happen before the key is claimed, so none of them touches it. A refusal rolls everything back, so only a 2xx reply, a decline and `91` included, is stored and a repeat after a refusal is evaluated again. The same key with another body is `409 idempotency_conflict`, against a stored reply only. Two bodies are the same when their parsed fields are: the key is the SHA-256 of the re-encoded request, so whitespace and key order do not count and an `expires_at` in another time zone is the same instant. For a token request the card number in that hash is replaced by the rule it resolves to, so no hash of a card number is stored. A duplicate that arrives while the first is running waits on the claim and gets the first reply. If the database fails, the transaction rolls back and the answer is an unstored 503, so a request never ends half done.
- **Expired token replies.** The stored reply of a token request holds the token itself. The contract deletes it when the token expires; the mock deletes it, and the token row with it, at the start of the next token request. Nothing observable differs, because a repeat of the same body after the expiry has an `expires_at` in the past and is a 400 before the key is looked at. This amends ADR 0021's "rows are never deleted" for that one route.

**Tests.** The contract file itself is checked by `test/contracts/acquirer_contract_test.go` (Drizzle and Pour's reference test, with the path and one comment changed). Every request the mock tests send and every reply they get is also validated against the file with kin-openapi's `openapi3filter`, behind the shop's real router. They check each card's code, the token refusals, expiry on a fake clock, the 400, 401, 403, 404, 409 and 422 cases, a duplicate-request test and a twenty-concurrent-request test for each of the five operations on a pool of two connections, twenty keys racing for one token, and P3: no table holds a card number, and the shop's own API schema has no card field.

**Test dependency.** `github.com/getkin/kin-openapi` v0.153.0, used only by tests (`test/contracts`). Drizzle and Pour's reference test already uses it, so the copied test needs it anyway and the mock's checks reuse it. It is not linked into the `shop3` binary.

## Considered Options

- **Hand-written schema checks instead of kin-openapi.** Rejected: they would drift from the contract file and cannot prove the mock matches it.
- **`pb33f/libopenapi` instead of kin-openapi.** Rejected: the reference test already uses kin-openapi, and a second validator would be a second dependency for the same job.
- **An `Acquirer` adapter for the mock in this task.** Not needed to serve the contract, and it would fix the in-process or loopback choice before the payment task has weighed the pool-deadlock risk. Deferred to that task.
- **Only the two operations `network-sim` serves first.** The shop needs capture and refund for orders and refunds, and the mock has to stand alone. All five are served.
- **Storing the card number in `mock_tokens`** (the data model sketch had a `card` column). A card number stored anywhere breaks the strictest reading of P3, and the response code is all the mock needs. The column is the response code instead.
- **Reaching a card's outcome from the number's last digit.** Rejected: six named numbers are easier to list in documentation and to extend.
- **A second idempotency helper for the mock.** Rejected: the claim-first store already has the contract's semantics once its scope and fingerprint are chosen.
- **An in-memory mock.** Rejected: duplicate and concurrent requests across processes are the point, and the shop already has Postgres.
- **A timeout card that sleeps.** Rejected: the 91 reply does not wait in the contract, and a sleep would only slow every test.

## Consequences

- The mock is for local runs and tests. It has one merchant, no rate limit, no clearing file and no card expiry or velocity checks.
- `SHOP3_ACQUIRER_API_KEY` has a public development default, so a shop with `SHOP3_ACQUIRER=mock` that is reachable by others lets them capture and refund. Compose publishes the shop on localhost only.
- Only `mock_authorizations` keeps its rows; a sweeper is a later task if it grows. Expired `mock_tokens` rows are deleted with their stored replies at the next token request.
- A change to the Drizzle and Pour contract means copying the file again and re-running the reference test and the mock's live checks.
- A `network-sim` adapter later calls the same contract with the same key variable.
