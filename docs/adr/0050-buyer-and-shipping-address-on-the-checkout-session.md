---
status: accepted
---

# A buyer and a shipping address on the checkout session; goods wait for an address

Decided by Denton, 2026-12-09 (sprint 8 approval: the shop requires an address for goods, stores it on the order, shows "Ship to", and gives the Bag page a form; the gateway, not the model, sends the owner's profile). The field names, the storage, the readiness rule and the echo were picked by Claude under his delegation, 2026-12-09. Amends ADR 0013's list of ACP parts the shop ignores: `buyer` and `fulfillment_details.address` are now taken.

## Context

A checkout session had no buyer and no destination: `fulfillment_options` was always empty, the OpenAPI file said ACP's `buyer` and `fulfillment_details` were ignored, and an order of goods had nowhere to go. Allowance is adding an owner checkout profile that its gateway sends to the shop before it pays, so the shop needs a place to take it, and a rule that an order of goods has a destination.

The shop follows ACP version 2026-04-17 (ADR 0013). In that version an update request carries `buyer` (`first_name`, `last_name`, `full_name`, `email`, `phone_number` and more; `email` is required) and `fulfillment_details` (`name`, `phone_number`, `email` and `address`). The address is `name`, `line_one`, `line_two`, `city`, `state`, `postal_code` and `country`, all but `line_two` required. ACP sets no lengths. There is no top-level `fulfillment_address`: that name is from the older 2025-09-29 shape.

## Decision

- **Field names are ACP 2026-04-17's.** `update_checkout_session` (REST `POST /checkout_sessions/{id}` and the MCP tool) takes `buyer` and `fulfillment_details.address`. Differences from the sprint plan's words: the plan's `fulfillment_address` is `fulfillment_details.address`; the plan's buyer "name" is `full_name` (one field, as a profile holds one name; `first_name` and `last_name` are ignored); "phone" is `phone_number`; and the region a profile holds goes in `state`. Over REST, other buyer and fulfillment fields are ignored. The MCP tool's input schema lists only the kept fields and refuses others, as it does for every tool argument.
- **What is kept and checked.** The buyer keeps `full_name`, `email` and `phone_number`; the address keeps its seven fields. Every field is trimmed and must be plain text with no control character. Limits: 100 characters, a postal code 20, a phone 32, an email 254. An email must be a bare address (`net/mail`). Required: a buyer's `email`, and the address fields ACP requires. `country` is two letters, stored upper case. A bad field is an `InputError` with its JSONPath, so REST answers 400 `invalid_request` with `param`, MCP answers a tool error, and the Bag page shows the field's sentence.
- **An update takes items, a buyer, an address or any mix**; at least one is required. The buyer and the address replace the stored ones and never re-price the session (P5): `SetShipTo` writes only the buyer, the address, the status, the messages and the expiry, and restarts the 15 minutes like any change. An item update keeps the stored address.
- **Readiness.** A session holding goods is `not_ready_for_payment` until it has an address, with a `missing` message at `$.fulfillment_details.address`. Create, item updates and address updates all compute it from one function. A session with no goods (empty, NFTs only, unknown products) gets no address message; it is not ready for its own reasons, and an address does not change that. A buyer alone does not make a session ready. `complete` refuses a session without an address with the existing not-ready answer: 409 with the session, and the Bag page's `not_ready` notice.
- **Storage.** Migration 00012 adds nullable `buyer` and `ship_to` jsonb columns to `checkout_sessions` and `orders`. The approved payment copies both from the locked session into the order. `orders.deliver_to`, the NFT wallet, is not reused. The order page's query adds `ship_to` only, so the page can never read the buyer's email or phone.
- **The session does not echo the buyer or the address.** MCP `get_checkout_session` results reach models, and the address and contact details are kept away from them. The status and the messages tell a payer what it needs.
- **The order page shows "Ship to"**: name, lines, city, state, postal code and country.
- **The Bag page gets an address form** (no script): `POST /bag/address` with the seven fields and the form key. Any other field is a 400, as on every page route. A bad field shows the bag again with a 400, the sentence and the typed values, and stores nothing. The card form shows only once the bag is ready, so a person fills the address first. Duplicate and concurrent posts of one key apply once, on the same idempotency claim as the other page posts.
- **MCP.** `items` becomes optional on `update_checkout_session`. The idempotency fingerprint covers the normalized items, the buyer and the address, so a key reused with another address is refused, not replayed.

## Considered Options

- **The plan's `fulfillment_address` at the top level.** Rejected: it is not in the version the shop pins, and an ACP agent built for 2026-04-17 would send `fulfillment_details`.
- **Accept both names.** Rejected: two spellings for one field, and the second matches no current client.
- **Plain text columns per field.** Rejected: fourteen columns per table for values the shop only stores and shows; the session lines are already jsonb (ADR 0022).
- **Address message added at read time.** Rejected: the stored status would disagree with the messages a reader sees. The message is stored with the status it explains.
- **Echo the buyer and address in the session**, as ACP allows. Rejected for the model-facing reason above; a payer that needs them already has them.
- **Optional address.** Rejected by Denton: an order of goods with no destination makes no sense.

## Consequences

- Every goods checkout now needs an address before it can be paid: the sample buyer, the e2e, contract and Playwright paths send one. Allowance's goods purchases fail until its gateway sends the profile, so the two repositories merge together.
- Personal data is stored in plain columns (testnet, no encryption at rest). The purge removes an expired, unpaid session with its copy; a paid session and its order keep theirs as long as they exist.
- An order's page now shows its buyer's name and address, and the front page links every recent order by its ID. Anyone who opens the front page can therefore read the addresses of recent goods orders. On a public deploy that is a privacy exposure of real people's addresses if they type real ones; the demo data is made up, and the hosted shop is testnet only. Closing it (unlinked order IDs on the front page, or the address shown only to the page session that paid) is a follow-up for Denton.
- A later ACP release that renames these fields means editing the request decoding, the OpenAPI file and the tests, as for any field (ADR 0013).
