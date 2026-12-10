---
status: accepted
---

# The design refresh: flat shop theme, one control height, solid and outlined buttons; the front page keeps its art

Decided by Denton, 2026-12-09 (the sprint 8 design refresh, and the rule that the front page keeps its receipt and SVG animation, its big image, every word, its layout and its slogan, and takes only the new colours, type and buttons). The token values, the class mapping and the patterns not adopted were picked by Claude under his delegation, 2026-12-09. Amends ADR 0036; its text stands.

## Context

The three apps got a design refresh: a prototype drawing every Shop3 page and a list of suggestions. For Shop3 it asks for solid black and outlined buttons instead of glass, left-aligned captions with the price on the same line, a tighter type scale, flat surfaces with one 1px border, one control height and one radius, self-hosted fonts, and real pictures on plain stone tiles. The product pictures already exist (ADR 0049).

The prototype also draws a new front page without the receipt, the stamps, the ring and the ticker. Denton kept the current front page instead. The prototype uses inline styles throughout, which the pages' Content-Security-Policy (`style-src 'self'`) blocks. ADR 0036 says a token change is a new copy of `tokens.css` from the handoff, generated from a `tokens.json`; that file is not in this repo.

## Considered Options

**Where the new values live**
- **Regenerate `tokens.css` from a new `tokens.json`.** Rejected: there is no `tokens.json` or generator here, and adding one is a toolchain for a dozen values.
- **Override the tokens in `style.css`.** Rejected: two places would define the shop's colours.
- **Edit the `:root[data-theme="shop"]` block of `tokens.css` in place.** Chosen. The shared block and the Drizzle and Allowance blocks are untouched, because each repo vendors its own copy and restyles it in its own task.

**How the pages take the new look**
- **Rename classes and restructure markup to the prototype's.** Rejected: the Go page tests and the Playwright specs read today's classes, and nothing a visitor sees needs new markup.
- **Restyle the existing classes in `style.css`.** Chosen. `.btn` becomes the solid black button, `.btn-outline` the outlined one, `.caption` a left-aligned row. The one markup change is an `<h1>` on the shop grid naming its kind ("Goods" or "NFTs"), which the prototype draws left of the sort control and the page lacked.

## Decision

- **Shop tokens:** `--surface` `#efeeea` (the stone tile), `--line` `#dcdbd6`, `--ink-muted` `#5d5d58`. Two shop-only tokens: `--control-height: 44px` and `--control-radius: 0px`. A comment in the block says the values follow this ADR and are edited by hand.
- **One control height and radius.** `.btn`, `.btn-outline`, `.field input`, the sort button and the size squares all use the two tokens. The sizes are 44px squares, not the prototype's 48px, so every control is one height.
- **Flat surfaces.** No translucent `color-mix(..., transparent)` background is left on the bar, the sort bar, the sort button, the footer or the front-page doors: each is solid `--bg`, `--surface-raised` or `--ink`. Pictures sit on plain `--surface` tiles, and no rule reads the `--well` token. No blur (ADR 0036). The orders panel's band and column headers lose their veil fills; column headers are 12px muted type.
- **Type.** Page titles (the Bag, the shop grid, the order's "Thank you.") are 32px/38px; the product name 36px/42px and its price 22px/30px. Captions are 14px, name left and price right, the price never wrapping. The order's reached steps are bold with a 2px underline in their own colour, so an exception word keeps its tone.
- **The top bar keeps 72px** (the prototype draws 68px), because the frame also sits above the front page, whose layout is frozen. It becomes solid white.
- **The front page is frozen.** `home.templ` is not edited. Its rules in `style.css` keep their geometry, positions, sizes and animations; only colours, fills and type follow the tokens (the doors become solid). The page tests assert the receipt, the PAID stamp, the ring, the discs and the doors, and the Playwright front-page test checks the receipt is visible.
- **No `text-transform`** on any text a test reads, so the visible text stays the DOM text the specs match.
- **The fonts stay self-hosted.** `TestDesign_PagesLinkOnlySelfHostedFonts` renders every page and fails on a link to another origin, a Google Fonts URL, an `@import`, an inline style, or a font file the shop does not serve. `TestDesign_ShopThemeIsFlat` fails on glass, a well, or a control off the shared height and radius.

**Patterns not adopted**, because each would break a selector the tests read or invent a control the shop lacks: a `<select>` sort (the `<details>` menu stays), size `<button aria-pressed>` (the size links stay), quantity buttons (no route), the red rotated "PAID" stamp and order-number heading on the order page, the prototype's timeline markup (the existing steps are restyled), the "i" popovers (Drizzle and Allowance only), and the prototype front page's band, flow, dual-pane and steps sections.

## Consequences

- `tokens.css` now differs from the handoff copy in the shop block. A later handoff must carry these values, or this block is re-applied by hand.
- The sort menu opens right-aligned under its button, which now sits at the right edge of the row beside the heading.
- The front page and the other pages differ on purpose: the front page keeps its receipt, stamps and ticker while the rest of the shop is flat.
- Tests: `TestDesign_PagesLinkOnlySelfHostedFonts`, `TestDesign_ShopThemeIsFlat`, the heading asserts in `TestShopPage_GoodsGridSortAndCount` and `TestShopPage_NFTsSquarePixelPicturesInUSDC`, the front-page asserts in `TestHomeView_DoorsReceiptMotionAndOrders`, and the receipt check in the Playwright front-page test.

## Revisit when

- A `tokens.json` and generator arrive: move the shop block's values into it.
- Studio photos exist: they replace the sheet pictures on the same tiles.
- Denton redraws the front page: drop the freeze and follow the prototype there too.
