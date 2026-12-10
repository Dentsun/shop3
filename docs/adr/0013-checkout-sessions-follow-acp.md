---
status: accepted
---

# Checkout sessions follow the Agentic Commerce Protocol, version 2026-04-17

Picked by Claude on 2026-12-05 during the sprint run Denton delegated. It goes beyond the dependency delegation, so it is flagged for Denton's review in the decision log.

Partly superseded by ADR 0050: an update now takes `buyer` and `fulfillment_details.address` instead of ignoring them.

Agents buy goods through checkout sessions shaped after the Agentic Commerce Protocol (ACP), so any agent platform that speaks its checkout can use the shop. The project's early notes sketch a session body and the `API-Version` value 2026-04-17. Checking the sketch against the published schema (`spec/2026-04-17/openapi/openapi.agentic_checkout.yaml` and `examples/2026-04-17` in the ACP repository, read 2026-12-05) shows the sketch is the first release, 2025-09-29: the two do not match.

## Decision

The `/checkout_sessions` routes follow the published 2026-04-17 schema. `internal/api/openapi.yaml` is a hand-written OpenAPI 3.0.3 subset of it (the published file is 3.1, which `oapi-codegen` reads unreliably) and is the contract the shop publishes.

What the shop does with the schema:

- **Session.** `id` (`cs_` and a UUIDv7 in hex), `protocol.version`, `status`, `currency` (`usd`), `line_items`, `totals` (`subtotal` and `total`, integer cents), `messages`, `capabilities`, `created_at`, `updated_at` and `expires_at`. `fulfillment_options` and `links` are required by ACP and always empty. Every list serializes as `[]`, never `null`.
- **Line item.** `{id, item {id, name, unit_amount}, quantity, name, unit_amount, totals[]}`. Name and price are copied from the catalog into the session and never read back from it afterwards (P5).
- **Payment provider.** ACP has no `payment_provider` field. The session carries one handler in `capabilities.payment.handlers`: `id` `card_tokenized`, `name` `dev.acp.tokenized.card`, `psp` the acquirer's name (`mock` or `network-sim`), `config.merchant_id` the shop's merchant ID. A payer reads the provider's name from `psp` and looks the provider's URL up itself. The values of `version`, `spec`, `config_schema` and `instrument_schemas` are the ones ACP's own example uses; the shop serves none of those URLs.
- **Requests.** Create and update take `line_items: [{id, quantity?}]`. `quantity` (default 1, 1 to 100) is the shop's addition: the published request item has none. At most 20 lines. An item's `name` and `unit_amount` in a request are ignored. `currency`, if sent, must be `usd`. Other ACP fields (`buyer`, `capabilities`, `fulfillment_details`) are accepted and ignored, because a real agent sends them.
- **Headers.** Every route needs `API-Version: 2026-04-17`; a missing or different value is 400 with code `missing_api_version` or `unsupported_api_version` and a `supported_versions` list, as the ACP changelog describes. Every `POST` needs `Idempotency-Key` (1 to 255 characters; ADR 0021). `Authorization: Bearer <key>` is checked only when `SHOP3_API_KEYS` is set.
- **Errors** are ACP's `{type, code, message, param?}` with `type` one of `invalid_request`, `processing_error`, `service_unavailable`. They differ from the shop's own `/v1` routes, which answer `{error, message}`. Codes in use: `idempotency_key_required` (400), `invalid_idempotency_key`, `invalid_json`, `invalid_currency`, `invalid_request` (400), `unauthorized` (401), `not_found` (404), `not_cancelable` (405), `session_not_open` (409), `request_too_large` (413), `idempotency_conflict` (422), `internal_error` (500). A reused key with a different body is 422, as ACP says.
- **Status** values used: `not_ready_for_payment`, `ready_for_payment`, `completed`, `canceled`. A session past `expires_at` reads `canceled` (not ACP's `expired`: the state machine has one closed state for it).
- **Not-ready sessions.** An unknown product, an NFT or an empty list makes a session with status `not_ready_for_payment` and a `messages` entry (`type` `error`, code `not_found`, `unsupported` or `missing`, `param` the JSONPath of the item). ACP's example answers 400 for an unknown product; the shop answers 201 with the message, so an agent sees why in the session.
- **Cancel.** Canceling a canceled or expired session answers 200 with the canceled session, where ACP says 405. A completed session answers 405 with `Allow: GET`.
- **Update** of a completed, canceled or expired session is 409 `session_not_open`.

The README lists the ACP parts the shop leaves out. `complete` and the order are added by the payment task and follow the same schema (`payment_data.handler_id` and `instrument.credential.token`).

## Considered Options

- **The 2025-09-29 shape as the early notes sketch it, with `API-Version: 2025-09-29`.** Smaller, and it matches every note today. Four releases have followed it, and an agent built for the current version would be refused. Rejected.
- **Keep the sketch and still send 2026-04-17.** The header would claim a version the body does not follow. Rejected.
- **Copy the published OpenAPI file.** It is 3.1, brings the whole protocol (fulfillment, discounts, interventions) and needs a validator the shop does not otherwise use. Rejected for a hand-written subset.

## Consequences

- A later ACP release means editing `openapi.yaml`, the mapping file `internal/api/checkout_wire.go` and their tests. The tables and `internal/checkout` do not depend on the wire names.
- The other repositories' early notes still describe the old shape. Allowance's card checkout and the sample buyer must read the total from `totals[type=total]` and the provider from `capabilities.payment.handlers[0].psp`.
- Session IDs are capabilities: the ID, a UUIDv7 that is hard to guess, is the only thing that scopes a session and it is not tied to an API key, so any valid key can read, update or cancel a session whose ID it holds.
- The payment handler's URLs point at `acp.dev`, which the shop does not control.
