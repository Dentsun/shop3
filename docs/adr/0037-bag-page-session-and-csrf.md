---
status: accepted
---

# The bag, the page session and CSRF

Picked by Claude on Denton's direction (sprint 4 planning, 2026-12-07). Supersedes the read-only rule of ADR 0029 (no forms, no login, and `form-action 'none'`). ADR 0029's other rules stand: templ, vendored htmx, and no token, key or payer data on a page.

## Context

ADR 0029 made the page read-only. ADR 0036 said a bag, a session cookie and CSRF rules would arrive once people can buy from the page, and that is now the plan. A bag needs a place to keep its lines between requests. Its prices and totals must stay on the server, so the browser can name what to buy but never what it costs.

## Decision

- **Page session.** A page session is a random ID in a row of `page_sessions`. The browser holds it in the cookie `shop3_page`, as `<id>.<HMAC-SHA-256 of the id, keyed with SHOP3_PAGE_KEY>`. The cookie is `HttpOnly`, `SameSite=Strict` and `Path=/`, and it is `Secure` when `SHOP3_PUBLIC_URL` is https. A bad signature or an unknown ID gets a new session, never an error page.
- **The bag** is that session's open checkout session. Lines change through `checkout.Service.Update` under the row lock, so the catalog sets every price and total, as it does for any checkout (P5).
- **Paying** calls the shared payment step, the same function the `complete` API handler calls (ADR 0023). The page calls the checkout service in process, with the shop's merchant ID and the caller name `page`. It holds no API key.
- **Routes:** `GET /bag`, `GET /bag/quote`, `POST /bag`, `POST /bag/remove` and `POST /bag/pay`. Each `POST` takes an `Idempotency-Key` (ADR 0021). A form cannot set a header, so the form carries the key as a hidden field, made at each render.
- **CSRF** is `http.CrossOriginProtection` on every page `POST`, plus `SameSite=Strict` on the cookie. No token goes into a form.
- **CSP on page routes.** `form-action` changes from `'none'` to `'self'`. `connect-src` keeps `'self'` and adds the acquirer's origin, in `network-sim` mode only (ADR 0038). `script-src 'self'` stays, because the card script is a static file.

## Considered Options

- **A cookie-only bag.** Rejected: prices and totals would live in the browser's hands, and there would be no open session on the server to keep unchanged (P5).
- **A page session with a hand-made CSRF token in a hidden field.** Rejected: Allowance's ADR 0020 uses `CrossOriginProtection` and `SameSite` instead. A second method would make the two front ends behave differently, and a token adds state that these two checks do not need.

## Consequences

- A tampered or unknown cookie starts with an empty bag. The old bag's row stays in the database.
- Nothing purges `page_sessions` yet, so the table grows with each visitor who adds to a bag. A purge is a follow-up.
- `SHOP3_PAGE_KEY` is required. The development value appears only in the example env file and the Compose file (Compose does not read the example file, and the shop will not start without a key), and a hosted setup must refuse it (a later task).
- The cookie's `Secure` flag follows `SHOP3_PUBLIC_URL`, not the request. The hosted shop sits behind a proxy that ends TLS, so the shop never sees TLS on its own requests.
- The page logs error codes only, never the cookie, the key or a token.

## Revisit when

- A bag must follow a visitor across browsers, or outlast the cookie. That needs accounts, which are out of scope for v1.
- `page_sessions` needs expiry: a sweep, or a retention rule.
