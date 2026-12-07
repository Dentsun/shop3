---
status: accepted
---

# Card entry on the Bag page: the browser tokenizes at the acquirer

Picked by Claude on Denton's direction (sprint 4 planning, 2026-12-07). Builds on ADR 0014 (the acquirer interface) and ADR 0037 (the Bag page).

## Context

A card payment needs the card number at the acquirer and never at the shop. ADR 0014 keeps card numbers out of the shop, except inside the mock acquirer. The payer swaps the card for a one-time token at the acquirer's `payment_tokens` route, and the shop charges only the token. The Bag page must take a card. Denton ruled out a redirect to Drizzle's card page, so the open question is who makes the `payment_tokens` call.

## Decision

- The card inputs on the Bag page have no `name` attribute and sit in no form that submits them.
- `static/bag.js`, a static file with no inline script, reads the card when the buyer pays. It first calls `GET /bag/quote` for the token's bounds, then clears the number and expiry fields, then posts the card to `{SHOP3_ACQUIRER_BROWSER_URL}/v1/acquirer/payment_tokens` with a new `Idempotency-Key` for each click.
- It then posts only the token to `POST /bag/pay`.
- The bounds come from `GET /bag/quote`, computed on the shop's clock, with `expires_at` four minutes ahead. The acquirer refuses an expiry in the past or more than five minutes ahead, so the browser's clock never sets the bound.
- In mock mode the browser call goes to the same-origin `/mock-acquirer` path, and it checks the same bounds.
- `SHOP3_ACQUIRER_BROWSER_URL` is separate from `SHOP3_ACQUIRER_URL`, because the browser and the shop reach `network-sim` by different names.
- Without JavaScript the page says that the card step needs it. There is no server-side fallback.

## Considered Options

- **Post the card through Shop3's server.** The simplest. Rejected: the shop would receive card numbers, which breaks the rule that its API never accepts one and the log scan for test cards.
- **Redirect the buyer to Drizzle's card page.** Rejected: no redirect, on Denton's direction.
- **The browser posts the card to the acquirer, then the token to the shop.** Chosen.

## Consequences

- The acquirer must answer the browser's CORS preflight for the shop's origins: `Content-Type`, `Idempotency-Key` and `traceparent` allowed, method `POST`, no credentials, and `Vary: Origin` on responses. Its 429 replies carry `Retry-After`. The merchant the shop uses must be known to `network-sim` (`SHOP30000000001` by default). These are changes in the acquirer's own repository.
- The card number is in the buyer's browser for a moment, and then in the acquirer's request handling. The shop's process, logs, sessions and tables never hold it. The acquirer's logs follow its own rules.
- A declined token keeps the bag open, so the buyer can try another token.
- A browser-side failure (a 429, a 503, or no network) shows a plain sentence and sends nothing to the shop.

## Revisit when

- The acquirer offers a hosted card field that tokenizes inside the shop's own page. That would replace the post in `bag.js`.
- The acquirer changes its bounds, for example its maximum expiry.
