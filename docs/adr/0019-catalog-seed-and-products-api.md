---
status: accepted
---

# Catalog seed file and the products API

Picked by Claude on 2026-12-05 during the sprint run Denton delegated.

The shop sells 20 goods and 10 NFTs. The catalog is fixed and small, and later tasks (checkout, the NFT purchase, the MCP tools) read it by product ID. This task decides where the catalog lives and how it is read.

## Decision

**Seed file.** The catalog is `internal/catalog/catalog.yaml`, embedded in the binary and parsed strictly with `go.yaml.in/yaml/v3` v3.0.5 (already an indirect dependency through testcontainers). Unknown fields, malformed YAML, duplicate or badly formed IDs, a wrong price for the kind, a zero or negative price and a fractional price all stop the start. An empty file also stops it, because seeding it would deactivate the whole shop. The decoder truncates `35.5` to `35` for an integer field, so `Parse` also checks the YAML type of each price and refuses anything but an integer. The file path is not configurable. The API (`Decoder.KnownFields`) was checked against the package documentation on 2026-12-05.

**Product IDs** are the slugs in the file (`tee-black-m`, `stamp-01`), stored as a text primary key. The table also checks the slug pattern, the kind, and that goods carry only `price_minor` and NFTs only `price_base`.

**Seeding** happens on every start, in one transaction behind an advisory lock. It upserts by ID, rewrites only rows that differ (an unchanged reseed writes nothing), sets `active = false` for products the file no longer lists, and never deletes a row. A failure changes nothing.

**API.** `GET /v1/products` takes `q`, `kind`, `max_price_minor` and `max_price_base`. An empty value counts as absent and unknown parameters are ignored. `q` is split on whitespace and every term must appear, case-insensitively, as a plain substring of the name, description or category (`%` and `_` are literal; at most 100 characters). Each price filter is named for its unit and matches only products priced in that unit, so cents and USDC base units are never compared. A filter that contradicts itself (both price filters, a cents filter with `kind=nft`, a base filter with `kind=goods`), a negative price, an unknown kind and a price that is not an integer are all 400. There is no pagination: the catalog has 30 products. `GET /v1/products/{id}` returns one active product or 404. Errors are `{"error":"<code>","message":"<text>"}` with the codes `invalid_request`, `not_found` and `internal_error`; a 500 logs the real error and never puts it in the body.

## Considered Options

- **A JSON seed file.** No new parser, but no comments and awkward for long descriptions. Rejected for YAML.
- **`gopkg.in/yaml.v3`.** Not evaluated beyond this: it would add a second YAML module when `go.yaml.in/yaml/v3` is already in `go.sum`. Rejected.
- **`goccy/go-yaml`.** Not evaluated beyond this: it would be a new module with its own behaviour to learn, and the chosen one is already in `go.sum`. Rejected.
- **Seeding only into an empty table.** A catalog edit would never reach an existing database. Rejected.
- **Deleting products the file drops.** Later orders and sessions refer to product IDs; a row must outlive its listing. Rejected for `active = false`.
- **One `max_price` whose unit depends on `kind`.** Silent meaning changes and a price filter with no kind would have to compare cents with USDC. Rejected for one parameter per unit.
- **Postgres full-text search.** Stemming and ranking are not wanted for 30 products, and exact substring matching is easier to predict. Rejected.
- **Reading the file from a path at runtime.** Another variable and a way for the running shop to disagree with its tests. Rejected.

## Consequences

- Changing the catalog means editing the file and rebuilding the shop. The next start applies it.
- An ID must never be reused for a different product.
- The NFT contract's numeric product ID will need a mapping from these slugs, which the contracts task defines.
- Products rows are mutable: a reseed rewrites name, description and price in place. Checkout sessions and orders must therefore copy the name, the price and its unit when they are created and never read them back from `products`; that keeps the rule that a catalog change never alters an open session or a past order.
- A price filter in one unit hides every product priced in the other unit; a client that wants both kinds searches twice.
