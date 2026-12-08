---
status: accepted
---

# Hosted mode, rate limits and the purge

Picked by Claude on Denton's direction (sprint 5 planning, 2026-12-07; the `/mcp` amendment is from the sprint 4 decisions). Builds on ADR 0015 (the MCP server is an open storefront), ADR 0021 (idempotency) and ADR 0037 (the Bag page).

## Context

The shop is about to run on the public internet. Three things in its local setup are wrong there:

- Several defaults are published in `env.example` and Compose: the page key, the acquirer key, the admin key, the database login, an `http://localhost` public URL and the mock acquirer. A hosted shop that starts on any of them is open to anyone who has read the repo.
- The Bag routes take a card token and call the acquirer, and `/mcp` creates checkout sessions with no login. Nothing limits how often one client may call them.
- `/mcp` ignores `SHOP3_API_KEYS` on purpose, so that visitors' own MCP clients can shop. Its sessions and stored replies, and the page sessions and mock authorizations, were never deleted.

## Decision

**Hosted mode is an explicit flag.** `SHOP3_ENV` is `local` (the default, which starts exactly as before) or `hosted`. Anything else is refused. A hosted start refuses, naming the variable and never printing its value:

- a `SHOP3_PUBLIC_URL` that is not https (including the unset default);
- `SHOP3_PAGE_KEY`, `SHOP3_ACQUIRER_API_KEY` or `SHOP3_ADMIN_KEY` equal to the development value, and an unset acquirer key, which falls back to that value;
- an empty `SHOP3_API_KEYS` or `SHOP3_ADMIN_KEY`;
- `SHOP3_ACQUIRER` other than `network-sim`, so the built-in mock cannot run hosted;
- a `SHOP3_ACQUIRER_URL` or `SHOP3_ACQUIRER_BROWSER_URL` that is not https. The browser URL defaults to the acquirer URL, so the check runs on the resolved values;
- a `SHOP3_DATABASE_URL` whose user and password are the development pair `shop3:shop3` (this includes the unset default and Compose's URL). Only that pair is refused: a hosted database with its own password and the same user name is fine.

No development value is known for `SHOP3_API_KEYS`, so that variable is only required.

**Rate limits.** One in-memory token bucket per key (`internal/ratelimit`), refilled on the injected clock. A bucket holds `SHOP3_RATE_LIMIT_PER_MINUTE` tokens (default 60) and refills at that many a minute. There are two keys per request:

- the **page session**, taken from the verified cookie, at `SHOP3_RATE_LIMIT_PER_MINUTE`;
- the **client address**, at five times that (300 by default), so several people behind one address do not share one session's allowance. The factor is a constant in `cmd/shop3`, not a second variable.

A request with no valid cookie counts against its address only. `0` turns both off. The limit covers `GET /bag/quote` and `POST /bag`, `/bag/remove` and `/bag/pay`; the reads of `GET /bag` and the other pages are not limited. A request over its limit gets `429` with `Retry-After` in whole seconds. The check runs before the cross-origin guard and before the idempotency store, so a refused request reads no form, creates no page session, stores no key and sets no cookie.

`/mcp` joins the same address bucket (one instance, shared with the page routes) for `create_checkout_session` and `update_checkout_session`. The read tools are not limited. The handler wrapped around the SDK puts the client address in the request context; the two mutating tools take a token before they read anything or claim a key, and a refusal is a tool error ("too many requests ... wait N seconds"), which a model reads, rather than an HTTP error a client may treat as a broken transport. The `shortcut:` comment that marked `/mcp` as unlimited is removed.

**The client address.** It is `RemoteAddr` without its port. With `SHOP3_TRUST_PROXY=1` it is the rightmost `X-Forwarded-For` entry, the one the shop's own proxy appended; the header is ignored without it, so a client cannot choose its own bucket. An unreadable or missing header falls back to `RemoteAddr`. An IPv6 address counts as its /64. Set the flag only behind a proxy that appends the header, with no other path to the shop.

**One replica only.** Bucket state is in the process. Two replicas would each allow the full cap, and a restart empties the buckets. This is documented in the README. The shop runs one replica, so a shared store is not worth its cost. Buckets that have refilled to full are forgotten once a minute, so memory follows recent clients, not all clients.

**Host check behind a proxy.** The MCP SDK refuses a request with 403 when the local address is loopback and `Host` is not (its DNS-rebinding guard). A proxy on the same host reaches the shop over loopback with the public name in `Host`. With `SHOP3_TRUST_PROXY=1` the shop turns the guard off. `/mcp` is public, takes no key and holds no cookie, so a rebinding page gains nothing there. With the flag unset (local runs) the guard stays on. Both cases are tested.

**The purge.** `internal/purge` runs in one transaction, on a ticker (`SHOP3_PURGE_EVERY_MINUTES`; default 10 when hosted, off locally, `0` off), and deletes:

- checkout sessions whose `expires_at` is more than 24 hours past and whose status is not `completed`, unless an `orders` row or a `payments` row names them. `payments.session_id` has no foreign key, so the database would not stop the delete, and a pending payment's reconciler needs its session. Sessions of declined attempts therefore stay. The 24 hours are a grace: the Bag page shows "your bag was cleared" from the lapsed session, and a purge at expiry would remove that;
- `page_sessions.checkout_session_id` is a foreign key, so the purged sessions are detached first. Page sessions left with no bag and idle for 24 hours are deleted; a cookie for one stays valid, because the next add makes the row again. A page session pointing at a live or completed session is not touched;
- `idempotency` rows older than 24 hours. A client repeating a request with the same key after that runs it again; the reply window is 24 hours;
- `mock_authorizations` older than 24 hours that no order's `lifecycle_id` names, so a later refund of a paid order still finds its authorization. Expired `mock_tokens` are not added: the mock already sweeps them on each token call.

The cutoff comes from the injected clock. No migration.

## Considered Options

- **Traefik's rate-limit middleware.** Rejected: the Compose fallback behind Caddy would behave differently, and the limit is per page session, which a proxy cannot see.
- **Infer hosted from an https public URL.** Rejected: implicit, and a mistyped URL would turn the refusals off.
- **No limit.** Rejected: the bag is a card-authorization endpoint open to the internet, and `/mcp` creates rows with no login.
- **Keys on `/mcp`.** Rejected in the sprint 4 decisions: visitors' own MCP clients are meant to shop there. The per-address limit and the purge answer the abuse instead.
- **A shared limiter (Redis, or a table).** Rejected: a second moving part for a one-replica deployment.
- **Refuse any database URL in hosted mode that matches the default exactly.** Rejected as too narrow: Compose's `shop3:shop3` URL differs from the default only in its host.
- **Delete page sessions outright after 24 hours.** Rejected: a page session pointing at an order's session or at one extended through the REST API would lose its bag for no gain.

## Consequences

- S6.2's ConfigMap and Secret must set `SHOP3_ENV=hosted`, `SHOP3_TRUST_PROXY=1`, https URLs, a real database login, the three keys and `SHOP3_ACQUIRER=network-sim`. Placeholder URLs that are not https fail the hosted start on purpose.
- The Bag script shows its generic "unavailable" sentence when `GET /bag/quote` answers 429; a person retrying within the minute is the case it covers.
- Every limited request through Compose and the browser tests comes from one address. The default address cap is 300 a minute, far above what those suites send.
- A client behind a shared address (an office) shares 300 a minute. Raise `SHOP3_RATE_LIMIT_PER_MINUTE` if that bites.
- The idempotency purge and the retention are constants, not variables.

## Revisit when

- The shop runs more than one replica: the limiter needs shared state.
- Abuse of `/mcp` gets past a per-address limit: add keys or a proof-of-work step.
