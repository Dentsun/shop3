---
status: accepted
---

# The shared design system and the new front end

Picked by Claude on Denton's direction (design handoff for the three repos, 2026-12-06). Supersedes the parts of ADR 0029 that say `/` shows the catalog and that the shop has one page; the rest of ADR 0029 (read-only, templ, vendored htmx, 2-second polling) stands.

## Context

A design handoff gives Drizzle, Allowance and Shop3 one design system: a compiled `tokens.css` with three themes (`data-theme="shop"` here), Inter and JetBrains Mono as variable font files, a brand book and a screen file per page (a front page, a goods grid, an NFT grid, product, bag and order). The old page was one table of products and one of orders over a nine-line stylesheet. The new screens need pages the shop did not have, a sort menu and a Goods/NFTs switch, all inside the existing Content-Security-Policy (`style-src 'self'`, so no inline styles) and with nothing loaded from another origin.

## Considered Options

**Styles**
- **Extend the old `style.css`.** Smallest diff, but its colours, sizes and fonts are all different from the tokens, so every rule would be overridden and the two would drift. Rejected.
- **Replace it with a small stylesheet built on `tokens.css`.** Chosen: the tokens carry the theme, and the page stylesheet only lays out the screens, so a token change reaches all three apps the same way.

**Interactions (sort menu, Goods/NFTs switch, "Show more", size choice)**
- **Client-side JavaScript or a framework.** Rejected: a toolchain and a second rendering path for four links, and `script-src 'self'` would need a bundle.
- **htmx fragment requests with query parameters.** Chosen: each control is a real link (`/shop?kind=nfts&sort=low&show=16`) with `hx-get`, `hx-select` and `hx-push-url`, so it works with htmx off, Back works, and the server stays the only place that sorts and counts. The sort menu is a `<details>` element: it opens without script and closes because the swap replaces it.

## Decision

- `tokens.css`, `fonts/InterVariable.woff2`, `fonts/JetBrainsMonoVariable.woff2` and the two fonts' licence files are vendored into `internal/web/static` and embedded. `style.css` is new and uses only token variables plus the screen-specific values the tokens lack (stamp colours, the hero art).
- The layout sets `<html data-theme="shop">` and preloads both fonts. The CSP gains one directive, `font-src 'self'`: without it `default-src 'none'` blocks the fonts. Go's type table has no `.woff2`, so the package registers `font/woff2`; the pages send `nosniff`.
- Pages: `/` is the front page (CSS-only motion that finishes in about 3.5 seconds and is off under `prefers-reduced-motion`) with the live recent-orders list under it, still re-read from `/` every 2 seconds. `/shop?kind=goods|nfts&sort=name|low|high&show=N` is the grid with "20 items. Showing 8." and "Show more". `/products/{id}` is one product with its sizes. `/orders/{id}` is one order with a plain-text status line that polls while the order can still move. Every other route still reaches the API unchanged.
- The order page reads a new query with explicit columns (`GetOrderForPage`), so like the list it can never read the delivery address, the session or card fields.
- The brand rules win over the screen files where they differ: no blur on Shop3 (glass is Drizzle's), status as plain text with no dots, money out with a true minus sign (a refunded order's refund line), tabular figures everywhere.
- Nothing the backend lacks is drawn: there is no bag, no Add to bag and no bag count (follow-up issue), and goods tiles keep labelled placeholders until photos exist (follow-up issue).

## Dependencies this brings

| Dependency | Version | Why |
| --- | --- | --- |
| Inter (vendored font file) | variable, from the design handoff | All text. Licence SIL OFL 1.1, text in `internal/web/static/fonts/LICENSE-Inter.txt`. |
| JetBrains Mono (vendored font file) | variable, from the design handoff | Order IDs and product IDs. Licence SIL OFL 1.1, text in `internal/web/static/fonts/LICENSE-JetBrainsMono.txt`. |

The OFL allows bundling the fonts with software as long as the licence travels with them; serving it beside the files does that. The matching `docs/deps.md` entry and the spec's decisions-table line are a follow-up.

## Consequences

- The binary grows by about 90 KB of fonts. A token change is a new copy of `tokens.css` from the handoff, the same in all three repos.
- The product page and the shop sort and page the catalog in memory per request (marked `shortcut:`); fine for tens of products.
- Sizes were read from the "(M)" in product names until the catalog had a variant field. Answered by the `sizes` field on goods products (`catalog.yaml`, migration `00009_product_sizes.sql`): the product page reads that field and no name is parsed.
- The order page is as public as the order list: anyone who can reach the shop can read an order's lines and total. That was already true of the API's order route, which shows more.

## Revisit when

- People can buy from the page: then a bag, a session cookie and CSRF rules arrive, and ADR 0029's read-only rule is superseded in full. Answered by ADR 0037 (the bag, the page session and CSRF).
- Product photos exist: the CSP needs `img-src 'self'`.
- The catalog grows past a few hundred products.
