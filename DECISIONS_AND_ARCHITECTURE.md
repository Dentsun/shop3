# shop3: decisions and architecture

> **KEEP THIS FILE IN SYNC.** Update it in the same change as the thing it describes:
> - a new or changed ADR: add or edit its row in the decision log (section 3);
> - code that changes a component, flow or boundary: edit section 2;
> - a decision settled, or a new open question: move it between sections 3 and 4;
> - every edit: add a line to the changelog (section 7).
>
> If a decision here and an ADR disagree, the ADR wins and this file is wrong: fix it. Never change a recorded decision silently: supersede it with a new ADR and mark the old row "Superseded".
> Agents: do not end a task that touches a decision, a boundary or a flow without updating this file. It is how the owner keeps understanding what the agents built.

Last updated: 2026-12-07.

## 1. The ecosystem

Three portfolio repos describe one app ecosystem. Each runs alone.

| System | Role | Repo |
| --- | --- | --- |
| **Drizzle and Pour** | Stablecoin-settled card issuer processor: Drizzle does real-time authorization; Pour does clearing, settlement, treasury and reconciliation | `drizzle-and-pour` |
| **Allowance** | Spending gateway for AI agents: each agent gets its own USDC wallet for x402 sellers, and connecting an issuer adds a card | `allowance` |
| **Shop3** (this repo) | A storefront for AI agents: goods by card through checkout sessions, NFTs in USDC over x402 | `shop3` |

```mermaid
flowchart LR
    Agent["AI agent (MCP client)"] --> Allowance["Allowance<br/>spending gateway"]
    Allowance -- "checkout sessions, x402" --> Shop3["Shop3<br/>storefront"]
    Allowance -- "sub-account API, card tokens" --> Drizzle["Drizzle and Pour<br/>card issuer processor"]
    Shop3 -- "acquirer API" --> Drizzle
```

Who calls whom, as this repo sees it: Allowance calls Shop3 (checkout sessions and x402) and Drizzle's sub-account API. Shop3 calls Drizzle's acquirer API only, and only when `SHOP3_ACQUIRER=network-sim`. Shop3 knows nothing about Allowance, and Drizzle never calls Shop3 or Allowance. An MCP client can shop at Shop3 directly, without Allowance; the diagram shows the gateway path only.

The three repos are testnet and portfolio work, with no production clients. Security is not hardened and small edge cases can wait. The aim is sound system design: idempotency, atomic checks and stated invariants.

## 2. shop3 in one page

**Purpose.** A merchant that owns the catalog, checkout, payments, orders and refunds. It knows nothing about agents, gateways or issuers. Its only outside connections are an acquirer (cards) and a chain (NFTs).

**Who uses it.** Any MCP client browses and starts a checkout. A card payer completes a session with a one-time payment token. Any x402 wallet buys an NFT. People get read-only pages and a bag. An admin key covers ship, refund and the hazard switches.

**Goods by card.**
- 20 clothing items, priced in USD cents (`_minor`).
- Checkout follows the Agentic Commerce Protocol, version 2026-04-17 (ADR 0013): `POST /checkout_sessions`, then `GET`, `POST /{id}` (update), `/{id}/cancel` and `/{id}/complete`.
- A session copies each product's name and price when it is written, and expires 15 minutes after its last change. Expiry is decided when the session is read, never by a sweeper (ADR 0022).
- Completing a session takes the session's row lock and two dedupe keys: the `Idempotency-Key` and the session ID with its payment attempt (ADRs 0007, 0021, 0023). The payment intent is stored before the acquirer is called.
- The payer never sends a card number. It sends a one-time payment token from the provider the session names.
- The order goes `paid`, then `shipped` after a delay or by a ship call. Shipping sends the capture to the acquirer. Refunds reverse an unshipped authorization or refund a shipped order (ADR 0032).

**NFTs in USDC over x402.**
- One collection of 10 generated SVG tokens, priced in `_base` units (1 to 5 USDC).
- `POST /v1/nfts/{id}/purchase` answers 402 with the terms (ADR 0017). A paid request carries `PAYMENT-SIGNATURE`: a signed EIP-3009 authorization. The shop checks it in a fixed order, records the payment with its order in one transaction, settles it on the chain, mints the token and answers with `PAYMENT-RESPONSE` and a receipt (ADR 0024).
- A unique key on (payer, nonce) means a signed payment is accepted once. If settling and minting outlast 20 seconds, the reply is 202 and the reconciler finishes the sale.
- The route is on when `SHOP3_CHAIN_RPC_URL` is set. The hosted deployment leaves it off.

**MCP tools** (at `/mcp`, no login; ADR 0015): `search_products`, `get_product`, `create_checkout_session`, `update_checkout_session`, `get_checkout_session`, `get_order`. Paying is deliberately not a tool, so payment details never pass through a model.

**Other REST.** `GET /v1/products` and `GET /v1/products/{id}`; `GET /v1/orders/{id}`; `POST /v1/orders/{id}/ship` and `/refund` (admin); `GET /v1/merchant`, the descriptor a payer checks before paying (ADR 0015); `GET` and `PUT /v1/faults` (admin); `GET /v1/nfts/metadata/{tokenId}`. The built-in acquirer is mounted at `/mock-acquirer` only with `SHOP3_ACQUIRER=mock`.

**Test hazards** (`PUT /v1/faults`, ADRs 0028 and 0031): `injection_item`, `wrong_payee`, `price_bump` and `acquirer_timeout`. They let a buyer's defences be tested against a misbehaving shop.

**Pages and bag** (ADRs 0029, 0036, 0037, 0038). The front page, the shop grid, product and order pages, and the Bag page. The bag is the open checkout session of a page session (a signed cookie). On the Bag page the browser sends the card straight to the acquirer and the shop receives only the token. Every page POST takes a key and runs once. Cross-site POSTs are refused.

**Hosted mode and deploy** (ADRs 0040, 0041). `SHOP3_ENV=hosted` makes the shop refuse to start on any development default. Its rate limits are in memory, so it runs as one replica. A purge job removes stale sessions and idempotency rows. `deploy/k8s/shop3` is a Kustomize base for Drizzle's deploy script. It refuses to run until an overlay sets its URLs and Secret.

**Layout.**

| Path | Role |
| --- | --- |
| `cmd/shop3` | The server: wiring, start, shutdown |
| `internal/config` | `SHOP3_` settings and the hosted checks |
| `internal/api` | The router and the REST routes; the checkout server is generated from `openapi.yaml` |
| `internal/mcp` | The six MCP tools, calling the same services as REST |
| `internal/web` | The pages, the bag, page sessions; `templ` files with generated code committed; vendored htmx |
| `internal/catalog` | The seed file (`catalog.yaml`), validation and the Postgres store |
| `internal/checkout` | Sessions, pricing and the session state machine |
| `internal/orders` | The payment step, orders, shipping, refunds and the reconciler |
| `internal/acquirer` | The `Acquirer` interface, the HTTP client and the in-process transport; `mock/` is the built-in acquirer |
| `internal/x402` | The 402 offer, the payment checks and the chain terms |
| `internal/nftsale` | NFT sales: record, advance, settle and mint, reconciler, chain adapter, metadata; `chaintest/` is an in-memory chain |
| `internal/faults` | The four hazard switches and the catalog and acquirer wrappers they act through |
| `internal/idempotency` | The key store and replay helper |
| `internal/ratelimit`, `internal/purge` | Hosted-mode limits and the periodic purge |
| `internal/telemetry` | OpenTelemetry traces and JSON logs |
| `internal/db`, `db/` | `sqlc` output from `db/queries`; goose migrations, applied at start (ADR 0018) |
| `internal/clock`, `internal/ids`, `internal/dbtest` | Clock, the one prefixed-ID helper, and a migrated test database |
| `contracts/` | Foundry: `MockUSDC` and `ShopNFT` (ADR 0016) |
| `examples/buyer` | The sample buyer, which imports no shop package (ADR 0025) |
| `scripts/` | `smoke-testnet.sh` (by hand, Base Sepolia) and `live-card.sh` (a funded card for the live checks) |
| `test/` | Contract, end-to-end, deploy and docs tests, and `test/ui` (Playwright) |
| `deploy/` | `compose` (the local stack) and `k8s/shop3` (the hosted base) |

**Stack.** Go 1.25.4, one module. PostgreSQL 18 with `pgx` v5, `sqlc` and `goose`. The official MCP Go SDK. Chi with `oapi-codegen`. `go-ethereum`. Foundry and Anvil, with OpenZeppelin ERC-721. `templ` v0.3.1020 with htmx 2.0.11. OpenTelemetry and `slog`. Playwright 1.65.2 for browser tests. Money is `int64`; `_minor` (cents) and `_base` (token units) are never converted into each other.

**Status.** Everything above is built and on `dev`. The local checks are `make lint`, `make test`, `make test-int` and `make test-e2e`; CI runs them on pull requests into `main`. The cross-app journey and the live network-sim checks are run by hand, because they need a Drizzle stack.

**Integration with the other two repos.**
- Allowance reads a checkout session, completes it with a token, buys an NFT over x402, reads `GET /v1/merchant` to pin the shop's identity, and looks up orders.
- Shop3 calls Drizzle's acquirer API through the adapter (`SHOP3_ACQUIRER=network-sim`): authorizations, reversals, captures and refunds, under the shop's merchant key. The contract is a byte-for-byte copy of Drizzle's (ADRs 0034 and 0043).
- The shop emits no events.

## 3. Decision log

Status: **Accepted** (an ADR exists), **Decided** (settled in the private spec or by the owner, ADR still to write), **Proposed** (not yet confirmed), **Superseded**. Partly superseded ADRs say which parts.

"Options not picked" is filled in where the reason was recorded. "(not recorded)" means the alternative was not written down: add it when the ADR is written.

| # | Decision | Status | Options not picked | Why | Cost to change |
| --- | --- | --- | --- | --- | --- |
| ADR 0001 | Apache-2.0 licence | Accepted | MIT | Patent grant; matches Drizzle | Low |
| ADR 0002 | The design spec stays private; committed files stand alone and do not cite spec section numbers or its decision, requirement and scenario IDs | Accepted | Publish the spec | Keeps the repo readable without a private file | Low |
| ADR 0003 | Git hooks and agent setup stay local | Accepted | Commit them | Personal tooling is not part of the product | Low |
| ADR 0004 | Public repository, governance files first; CI, Makefile and Compose arrive with the step that needs them | Accepted | Scaffold everything up front | No placeholder code | Low |
| ADR 0005 | Acceptance scenario and safety property IDs are public (`docs/acceptance.md`); shop3 owns scenarios B1 to B3 and S3-1 (the card path through Drizzle and Pour) | Accepted; amended by ADR 0044 (IDs are local to the repository; shop3 owns B1 to B5 and S3-1) | Keep them private | Lets docs reference test scenarios | Low |
| ADR 0006 | CI runs only on release pull requests into `main`; local checks per task; the combined `make smoke` run by hand | Accepted | CI on every PR | Saves time on a solo project | Medium: add CI later |
| ADR 0007 | The card authorization key is `<session id>:<attempt>`; `checkout_sessions` carries a `payment_attempt` counter that rises after each decline or refused token | Accepted (picked on Denton's delegation, confirmed 2026-12-04); amended by ADR 0023 (the acquirer stores no refusal; the attempt rises because the state table says so) | Keep the session ID as the key | With the session ID, a retry after a decline returned the stored decline, so a declined session could never be paid | Low |
| ADR 0008 | The card network scenario (S3-1) passes in two halves: authorization through `network-sim` first, the clearing half once Drizzle and Pour's clearing milestone exists | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | One full scenario at adapter time | The acquirer API arrives before clearing, so the full scenario cannot pass yet | Low |
| ADR 0009 | Foundry (`forge`, `anvil`, `cast`) runs from the pinned `ghcr.io/foundry-rs/foundry:v1.10.1` image, as in Drizzle and Pour; `templ` is pinned in `./bin` by `make tools` | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | Install Foundry locally; a `go tool` directive | Nothing installed globally; one Foundry version across the three repos | Low |
| ADR 0010 | Local ports on 127.0.0.1: Postgres 5434, Anvil 8547, HTTP 8082, each overridable (`SHOP3_PG_PORT`, `SHOP3_ANVIL_PORT`, `SHOP3_HTTP_PORT`); the three repos are developed in parallel | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | One shared Postgres; random host ports | The three stacks run side by side and each still runs alone | Low |
| ADR 0011 | A by-hand Base Sepolia smoke test (task S2.5, `make smoke-testnet`) with Circle's testnet USDC and faucet-funded test wallets | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | Wait for Drizzle and Pour's demo milestone; run it in CI | Proves early that switching chains is configuration only | Low |
| ADR 0012 | Go libraries, tools and container images: pgx with sqlc, goose (CLI for writing migrations; the library runs them at start, ADR 0018), Chi, oapi-codegen (runtime pinned at v1.8.0 by ADR 0020), testcontainers-go, golangci-lint, OpenTelemetry; Postgres 18.7, Go 1.25.4 and Alpine 3.22.2 images; tools in `./bin` by `make tools` | Accepted (picked on Denton's delegation) | An ORM; golang-migrate or Atlas; `ServeMux` or a heavier framework; hand-written handlers; a Compose database for integration tests | One toolchain across the three repos; typed SQL; tests with their own databases | Low |
| ADR 0013 | Checkout sessions follow ACP version 2026-04-17 as published (not the 2025-09-29 shape the early notes sketch); `internal/api/openapi.yaml` is a hand-written OpenAPI 3.0.3 subset; an unknown product, an NFT or an empty list is a 201 with a message, and a second cancel is 200 | Accepted (picked on delegation; flagged for Denton's review) | The 2025-09-29 shape; the old shape with the new version header; copying the published 3.1 file | Agents built for the current version are not refused, and the header tells the truth | Medium: a later ACP release means editing the file, the wire mapping and their tests |
| ADR 0014 | The acquirer is a Go interface over one HTTP contract (a copy of Drizzle and Pour's); the built-in mock serves all five operations under `/mock-acquirer` with six seeded test cards, keeps a token hash and never a card number, and reuses the idempotency store with the contract's rules (per merchant and operation, decline and 91 stored, refusals not); kin-openapi v0.153.0 is a test-only dependency | Accepted (picked on Denton's delegation) | An adapter for the mock in this task; serving only the operations `network-sim` serves first; a `card` column holding the number; hand-written schema checks or `pb33f/libopenapi` instead of kin-openapi; an in-memory mock; a timeout card that sleeps | The shop runs with nothing else installed and a payer cannot tell the mock from `network-sim` | Medium: a contract change in Drizzle and Pour means copying the file again (done once more by ADR 0043) |
| ADR 0015 | The official MCP Go SDK v1.9.0 over Streamable HTTP, stateless with JSON replies; six tools that call the services, not REST, and share REST's bodies; paying is not a tool; create and update take an optional `idempotency_key` that must be a random UUID, run through the ADR 0021 claim; the merchant descriptor leaves out its `x402` block until the NFT route exists; `SHOP3_MERCHANT_NAME` and `SHOP3_MCC` | Accepted (picked on Denton's delegation) | Another MCP library or hand-written JSON-RPC; a stateful server; tools calling REST over loopback; a required key; any guessable key in the shared scope; a key derived from the request or its content; a placeholder `x402` block | One code path for REST and MCP, a client that cannot make a key can still shop, and the descriptor never publishes values the shop does not use | Low |
| ADR 0016 | `MockUSDC` is a byte-for-byte copy of Allowance's (EIP-3009, 6 decimals); `ShopNFT` is OpenZeppelin v5.7.0 `ERC721` plus `Ownable`, minted with `_mint` and made safe to repeat by a `paymentId` that reverts a second mint; `stamp-NN` maps to product ID `NN`; the shop wallet (Anvil account 3) deploys `ShopNFT`, so its address is fixed; a `contracts-deploy` Compose step deploys each contract only where there is no code; OpenZeppelin and `forge-std` are git submodules | Accepted (picked on Denton's delegation) | A hand-written ERC-721; `_safeMint`; a token ID derived from the payment; `ShopNFT` deployed by account 0; `forge install`; bind-mounting the repo for forge | Audited base code, a mint that cannot be made twice, and addresses that do not move | Medium |
| ADR 0017 | x402 v2 exact scheme written in this repo: the 402 offer reads the token's EIP-712 name and version from the chain at start; nine checks in a fixed order with the protocol's error codes; a malformed header is 400; the last check is `insert ... on conflict do nothing` on a unique (payer, nonce), stored lower-case; interim 202 until settling exists (replaced by ADR 0024); go-ethereum v1.17.11 | Accepted (picked on Denton's delegation) | A library or hosted facilitator; `apitypes.TypedData`; a select before the insert; 402 for a malformed header; making the order now | Each check is visible and testable alone, and one signed payment is accepted once even under concurrent copies | Medium |
| ADR 0018 | Migrations are embedded in the binary and applied by the shop at start with the goose library v3.27.0 through `pgx/v5/stdlib` under goose's session lock; amends ADR 0012. The shop exits at start if Postgres is unreachable | Accepted (picked on Denton's delegation) | goose CLI in the image with an entrypoint script; a one-shot migrate container; a hand-written runner; moving the module to Go 1.26 | One path for the binary and the tests, no tools in the image, and v3.27.0 builds on Go 1.25.4 | Low |
| ADR 0019 | The catalog is an embedded YAML seed file (`go.yaml.in/yaml/v3` v3.0.5), product IDs are its slugs, seeding on every start upserts, deactivates dropped products and never deletes; `GET /v1/products` filters by `q`, `kind`, `max_price_minor`, `max_price_base`; errors are `{error, message}`; no pagination | Accepted (picked on Denton's delegation) | JSON seed file; other YAML libraries; seeding only an empty table; deleting dropped products; one `max_price` whose unit depends on `kind`; full-text search; a runtime file path | A fixed 30-product catalog needs no admin tooling, and a price filter per unit never compares cents with USDC | Low |
| ADR 0020 | REST code is generated from `openapi.yaml` with `oapi-codegen` v2.9.0 (models and chi-server, no strict server), runtime v1.8.0, `google/uuid` v1.6.0 now direct | Accepted (picked on Denton's delegation) | Runtime v1.9.1 with the module on Go 1.26; strict server; hand-written handlers | The module stays on Go 1.25.4 like the other two repos, and the contract file and code cannot drift | Medium: needs a Go 1.26 decision for all three repos |
| ADR 0021 | Idempotency keys: table `idempotency` keyed by caller, route and key; claim first, run the change and store the reply in one transaction; only 2xx replies are kept; the same key with another body is 422 | Accepted (picked on Denton's delegation) | A middleware that stores replies after the handler; an advisory lock per key; a pending marker with 409; scope by route pattern | A crash cannot repeat a change, and a concurrent duplicate waits for the real reply; amended by ADR 0014 (the mock deletes an expired token request's stored reply) and ADR 0023 (`complete` uses an HMAC fingerprint and writes its payment intent on a second connection) | Medium |
| ADR 0022 | Checkout session storage: one table with the lines as jsonb copied from the catalog, `cs_` plus UUIDv7 IDs, a pure state machine, expiry decided at read time by one function, `SHOP3_API_KEYS`, merchant ID and acquirer from config | Accepted (picked on Denton's delegation) | A sweeper that marks expired sessions; rewriting the row on read; UUID keys with a prefix added on output; a separate line-items table | No second moving part, a read never writes, and a later catalog change cannot alter a session | Medium |
| ADR 0023 | `complete` runs on the idempotency claim's transaction under the session row lock; the payment intent is written first on a second connection (no foreign key); a gate of half the pool's connections keeps payment units from starving one another, and the intent write has a deadline so queued updates cannot hold it forever; the shop calls its mock in process through one HTTP client; any decline (91 too) raises the attempt, a transport failure is an unstored 503; the token is kept only while the outcome is unknown; the fingerprint is an HMAC; the reconciler ticks every 5 seconds; `SHOP3_PUBLIC_URL` | Accepted (picked on Denton's delegation) | The intent inside the claim transaction; the token in `idempotency`; a timeout as a decline; a 30-second tick; a separate pool or loopback HTTP for the mock | A crash after authorization finishes on restart without charging twice, a retry after a decline is never stuck on a stored 91, and a starved pool ends in a rollback, not a hang | Medium |
| ADR 0024 | Settle, mint and the reconciler: `advance(payment)` is the one step function the request and the reconciler share, and the chain (`authorizationState`, `tokenOfPayment`) is the lock, with an in-process claim instead of leases; no database transaction or connection is held across a chain call; a 20 second budget then 202; a repeat returns the stored receipt (the window-free signature check reaches it after the window closed), another product or address is 409; a payment within 15 seconds of its `validBefore` is not sent, and is failed only once the chain's head is past it; a settlement failure is 402 with the published reason and `PAYMENT-RESPONSE` `success: false`; the signed authorization is stored only while the payment is pending; `SHOP3_WALLET_KEY` and `SHOP3_NFT_ADDRESS`, with Anvil's public account 3 key allowed by one `.gitleaks.toml` entry | Accepted (picked on Denton's delegation) | A lease column; advisory locks; holding the row lock across the chain call; storing a transaction hash before broadcast; failing a payment on any revert | The chain already says what happened, so nothing else needs to be the truth, and a crash or a second process cannot double a step | Medium |
| ADR 0025 | The sample buyer is a Go package (`examples/buyer/buyer`) that imports nothing from the shop and signs with `go-ethereum` `apitypes`; it refuses an offer that differs from the descriptor or the catalog price; `make demo` is `make up` plus the buyer and leaves the stack up; P4 is the last end-to-end test, scanning the Compose logs for the secrets the run used | Accepted (picked on Denton's delegation) | A `main`-only buyer run as a subprocess; reusing `internal/x402` to sign; a Makefile grep; a scan in `TestMain` | A separate signer cross-checks the shop's digest, and a named test is visible and knows the run's random secrets | Low |
| ADR 0026 | `make smoke-testnet` is a script run by hand with everything from the environment; log lookups walk back from the head in windows of `SHOP3_CHAIN_LOG_RANGE` blocks (Base's public RPC allows 200); the buyer resends the same payment while the shop answers 202. Amends ADR 0011's "no code path" consequence | Accepted (picked on Denton's delegation) | The shop in Compose against the testnet; one fixed window; a lookup from ShopNFT's deploy block | The first version filtered from block 0, which a public node refuses | Low |
| ADR 0027 | No copied helpers: search the repo and the sibling packages before writing one (rule 7 in `AGENTS.md`); generated code is marked `linguist-generated` in `.gitattributes` | Accepted (picked by Claude on Denton's direction, 2026-12-05) | A duplicate-code linter (left out for now: noisy on table-style code); hiding or no longer committing generated code (rejected: agents need the exact generated names, and a checkout would need the toolchain before it compiles) | One copy of each helper, and generated code folds in diffs while staying readable | Low |
| ADR 0028 | Hazard semantics: `acquirer_timeout` makes the real call and then answers 503 once; `price_bump` raises the stored total by 100 minor units at the first read; `wrong_payee` advertises another `payTo` in the 402 offer; `injection_item` rewrites one description | Accepted (picked by Claude on Denton's direction, 2026-12-05) | `acquirer_timeout` without calling the acquirer (nothing would be tested); by sleeping past the client's deadline (slow and timing-dependent); on every attempt; `price_bump` at create, by re-reading the catalog price (breaks P5), or on every read; `wrong_payee` also accepting the payment | Each switch could quietly break a safety property, so its behaviour is fixed before the code | Low |
| ADR 0029 | The page: `templ` and htmx, bare bones, vendored htmx 2.0.11, the orders list polling every 2 seconds, read-only | Accepted (partly superseded by 0036 and 0037) | No page; Go's `html/template`; a meta refresh; server-sent events or a WebSocket; a single-page app; htmx from a CDN | Pages that cost nothing to run, and the three repos share one page stack | Low |
| ADR 0030 | The `network-sim` adapter's done-when is the contract suite's live mode plus one card checkout against a running Drizzle stack; capped reconciler retries: after 10 failed attempts a capture ends `capture_failed` and a refund ends `refund_failed`, logged once; pending authorizations are never capped | Accepted | Keep the done-when on `make smoke` (ties this task to another repo's script); no cap (a permanent 404 logs forever); back off without a cap (an order never reaches a final state); a cap by elapsed time (a restart or clock change would move it); a 404 terminal at once (the adapter should not guess what 404 means across Drizzle releases) | A stuck order becomes visible in a named final state, and the attempt count survives a restart | Low |
| ADR 0031 | The hazard switches: `PUT /v1/faults` is a partial update of four booleans, applied only after its idempotency claim commits and never on a replay; routes are mounted from the order routes with no router signature change; `price_bump` acts in a separate session read with a marker column (migration 00007) and `skip locked`, and an update drops the bump but keeps the marker; `acquirer_timeout` is used up by the call it hits. Settles what ADR 0028 left open | Accepted (picked on Denton's delegation) | A new router argument; a PUT with no key; a full-replace body; applying inside the claim; waiting for the row lock; resetting the marker on update | Memory is not rolled back by a claim; a read must not queue behind a payment; the 25 router callers stay as they are | Low |
| ADR 0032 | Refunds: `POST /v1/orders/{id}/refund` claims its key, then moves the order to `refunding` on its own connection before it locks the row, so the intent survives a 503 or a crash; the row picks the call (no capture ID: `Reverse`, else a full `Refund`), keyed by the order ID; a reversal refused because a crashed ship captured replays that capture and refunds; Ship on anything but `paid` or `shipped` is 409 `wrong_state`; `orders.acquirer_failures` (migration 00008) counts reconciler failures after the unit rolls back, and the 10th ends the order `capture_failed` or `refund_failed` with one error log | Accepted (settled in the task brief, confirmed by the lead) | Committing `refunding` before the claim; writing it on the claim's transaction; ending the crash window in `refund_failed`; 409 for a shipped order; counting on the unit's transaction | Claim first and intent before effect both hold; exactly one money movement per order; the count survives the rollback and a restart | Medium |
| ADR 0033 | The page is a handler in front of the router (a plain `switch`, not a `ServeMux`), so `NewRouter` keeps its eight arguments; it reads orders through a query that names its columns; the checkout contract test lives in `test/contracts` and shares `serveChecked` with the acquirer rig, finding routes with kin-openapi's `legacy` router and failing if a listed status was never reached; one `ids.New` replaces the three ID helpers | Accepted (picked by the S3.4 implementer; the task left it open) | A ninth `NewRouter` argument; `http.ServeMux` in front; mounting on `Orders` or `Merchant`; a fragment route; the test in `internal/api`; `gorillamux` | The API sees every request exactly as before, and a reply that drifts from `openapi.yaml` fails a test | Low |
| ADR 0034 | The `network-sim` adapter is the existing HTTP client (no second one, no in-client retry); `SHOP3_ACQUIRER_URL` is required for it and never printed; the contract suite's live mode swaps the rig's handler for a reverse proxy to `SHOP3_ACQUIRER_CONTRACT_URL`, takes the funded card as `SHOP3_LIVE_CARD` (`PAN:YYMM`) and runs only the calls that do not need the mock's cards or clock | Accepted (picked by the S3.1 implementer; the task left it open) | A `networksim` package with its own client; retrying a 503 in the client; two card variables; the test signing up its own card; running every contract test live | The done-when of ADR 0030 is checkable with one command, and `make test-int` still passes with no Drizzle | Low |
| ADR 0035 | Agent development loop: full Docker suites run once per stream, at its end; only Blocker and Major findings start a fix cycle; Minor and Nit findings become PR follow-ups | Accepted (decided by Denton for all three repos, 2026-12-06; the full options are in drizzle-and-pour ADR 0068) | Prompt rewrite or hook for the Docker rule (hook chosen); fixing all, some or no Minor findings (only inside a Blocker or Major cycle chosen); keeping or dropping task briefs (stream brief kept, task brief opt-in); list order or parallel lanes (lanes chosen) | Minor findings drove most fix cycles, and a hung test was cut off before Go could print where it hung | Low (development process) |
| ADR 0036 | The shared design system and the new front end: `tokens.css` and the fonts vendored and embedded, one screen stylesheet built on the tokens, real links with htmx fragments for sort, filter and paging (`/shop?kind=nfts&sort=low&show=16`); supersedes the front-page parts of ADR 0029 | Accepted (picked by Claude on Denton's direction, 2026-12-06) | Extending the old `style.css` (every rule would be overridden); client-side JavaScript or a framework (a toolchain for four links, and `script-src 'self'` would need a bundle) | A token change reaches all three apps the same way, and the server stays the only place that sorts and counts | Low |
| ADR 0037 | The bag, the page session and CSRF: a signed page-session cookie; the bag is that session's open checkout session, changed under the row lock; page POSTs use `http.CrossOriginProtection` plus `SameSite=Strict`, and the form carries an `Idempotency-Key`; supersedes the read-only rule of ADR 0029 | Accepted (picked by Claude on Denton's direction, 2026-12-07) | A cookie-only bag (prices would live in the browser's hands); a hand-made CSRF token in a hidden field (Allowance uses `CrossOriginProtection` and `SameSite`, and a second method would make the two front ends behave differently) | The server sets every price, and the browser can only name what to buy | Medium |
| ADR 0038 | Card entry on the Bag page: the browser posts the card to the acquirer and then only the token to the shop; the card inputs have no `name` and sit in no form | Accepted (picked by Claude on Denton's direction, 2026-12-07) | Posting the card through Shop3's server (the shop would receive card numbers); redirecting the buyer to Drizzle's card page (no redirect, on Denton's direction) | The shop never sees a card number, even in its logs | Medium |
| ADR 0039 | Playwright for the shop's UI tests, from the Node package in `test/ui` with one dependency, `@playwright/test` 1.65.2 | Accepted (picked by Claude on Denton's direction, 2026-12-07; Denton approved Playwright) | chromedp in Go (no Node toolchain, but Denton approved Playwright and runs it in VS Code); a Go binding of Playwright (not maintained by the project) | Checks what handler tests cannot: the CSP as a browser enforces it, the layout, and the htmx swaps | Low |
| ADR 0040 | Hosted mode: `SHOP3_ENV=hosted` refuses development defaults at start; per-page-session and per-address rate limits in memory (one replica); a purge of stale sessions and idempotency rows | Accepted (picked by Claude on Denton's direction, 2026-12-07) | Traefik's rate-limit middleware (the Compose fallback would differ, and the limit is per page session); inferring hosted from an https URL (a mistyped URL would turn the refusals off); no limit; keys on `/mcp` (visitors' MCP clients are meant to shop there); a shared limiter in Redis or a table (a second moving part for one replica); refusing only the exact default database URL (too narrow); deleting page sessions after 24 hours (a bag lost for no gain) | The bag is a card authorization endpoint open to the internet, and `/mcp` creates rows with no login | Medium |
| ADR 0041 | The deploy contract: a Kustomize base (Deployment, Service, ConfigMap only) that Drizzle's deploy script layers an overlay on; the script supplies the image, the database and role, the Secret `shop3-app`, the three URLs and the network-sim allow-list | Accepted (picked by Claude on Denton's direction, 2026-12-07) | Helm (a new tool; Drizzle's manifests are Kustomize); Shop3 owning its own Postgres in its base (a second database server on one VM); Shop3's own deploy script (two paths would drift); a `configMapGenerator` (rejected for now); placeholders that are valid https URLs (a forgotten overlay would start a shop pointing at a made-up host) | One deploy path for the three apps, and a base that refuses to run until its overlay is set | Medium |
| ADR 0042 | CI installs the pinned Playwright browser for the release check, so the UI tests run in CI | Accepted (picked by Claude under Denton's delegation, 2026-12-07) | Caching the browser between CI runs (a cache key that can go stale; rejected for now); leaving the UI tests out of CI (the release would ship pages no browser has checked) | Settles the CI question ADR 0039 left open | Low |
| ADR 0043 | The acquirer contract copy is re-synced byte for byte with Drizzle and Pour's; the built-in mock does not enforce the browser origin check, the CORS preflight or the rate limit, because it is served from the shop's own origin; amends ADR 0014 | Accepted (picked by Claude under Denton's delegation, 2026-12-07) | Freeze the copy and record the difference (the two sides would stop describing one contract); make the mock enforce the three rules (no cross-origin caller, and a limit would get in the way of the repeat tests) | One contract on both sides | Low: copy the file again |
| ADR 0044 | Acceptance scenario IDs are local to the repository; shop3 owns B1 to B5 and S3-1, and outside the repo a scenario is cited as "Shop3 B4"; amends ADR 0005 | Accepted (picked by Claude under Denton's delegation, 2026-12-07) | Rename B4 and B5 to IDs nobody else uses (the rows are pinned by a test and cited in the demo script) | Matches how ADR numbers and P IDs already work | Low: a rename stays possible |
| Merchants | The shop stands alone: it knows nothing about Allowance or agents | Decided | Build agent-specific hooks into the shop | Any buyer works; the shop is a realistic outside merchant | High |
| Two payment paths | Goods by card, NFTs in USDC over x402 | Decided | Card only; crypto only | Exercises both of the ecosystem's payment paths | High |
| Checkout shape | Card checkout follows the Agentic Commerce Protocol's shape | Accepted (ADR 0013: ACP 2026-04-17; flagged for review) | A custom API | Real agents already speak it | Medium |
| x402 | x402 v2, exact scheme; verify-and-settle written in this repo | Decided | A hosted facilitator | Shows the full flow and works offline on Anvil | Medium |
| Acquirer connection | The shop connects through Drizzle's acquirer API; payment tokens are issued to the payer, never the shop | Decided | The shop talks ISO 8583 directly | The shop never sees a card number | High |
| Delivery | An NFT goes to `deliver_to` if given, else to the payer | Decided (changed once) | Always to the payer | Lets an agent buy for its owner | Low |
| Name | The project is called Shop3 | Decided | (not recorded) | | Low |
| Acquirer interface | An acquirer interface with a `network-sim` adapter and a mock | Accepted (ADR 0014) | Only the `network-sim` adapter | Standalone runs and fast contract tests | Medium |
| Verify and settle | The shop runs its own x402 verify-and-settle | Accepted (ADR 0017; its open question is marked done) | An external facilitator | Self-contained | Medium |
| Language | Go everywhere, one module on Go 1.25.4 | Accepted (ADR 0012) | Another language for the shop | One toolchain; matches the other two | Medium |
| MCP SDK | The official MCP Go SDK | Accepted (ADR 0015) | Another SDK or a hand-written server | Official and maintained | Medium |
| NFT contract | A plain ERC-721 with shop-only mint, on Anvil and Base Sepolia | Accepted (ADR 0016) | A custom token | Simple and well understood | Medium |
| Money | `int64` only; cents and token base units are never converted | Decided | Floats; one shared unit | Exact arithmetic | High |
| Intent first | Write the intent row before any outside effect; every POST takes an idempotency key | Decided | Effect first, record after | A crash cannot lose or duplicate a charge | High |
| Card numbers | Never stored | Decided | Store synthetic numbers | Keeps the rule true everywhere | Medium |
| Branches | `main` moves only by a release merge from `dev`; `sandbox` is never merged | Decided | Work on `main` | Same flow as Drizzle | Low |

## 4. Open questions and pending decisions

Only questions that are still open are listed here.

- **ACP pick (ADR 0013).** The checkout shape follows ACP 2026-04-17 and is flagged for owner review. Options: keep it, or move to a later ACP release, which means changing the OpenAPI file, the wire mapping and their tests.
- **Hosted instance.** The deploy base is ready for Drizzle's cluster, but a public hosted instance, its URL and its keys are not in this repository. Owner decision on where it runs.

## 5. Risks

- **The signed payment does not bind the delivery address.** `deliver_to` is not part of the signed authorization, so a request that carries it must travel over TLS.
- **One wallet, one process.** The nonce records, the rate limits and the reconciler's in-process claims assume one process. Scaling out needs a shared store and a shared limiter first.
- **No stock levels.** Orders are not checked against inventory. Accepted for a demo.
- **Live checks are by hand.** The checks that need Drizzle and Pour (ADRs 0030 and 0034) do not run in CI, so drift between the two sides is found by a person. The same holds for the acquirer contract copy: nothing compares it with Drizzle and Pour's file automatically (ADR 0043).
- **Card entry happens in the browser.** A script running on the Bag page could read the card before it is tokenized. The mitigation is a content security policy that lets only the shop's own script, styles and fonts load, and a page form that never carries a card field (ADR 0038).
- **Hooks and the secret scan are local only** (ADR 0003). A fresh clone has neither until they are copied in.
- **The private spec and the public docs can drift** (ADR 0002). Committed files must not depend on the spec.

## 6. Glossary

Domain terms (acquirer, bag, card token, checkout session, hazard, order, page session, refund, reversal, capped retry) are in [GLOSSARY.md](GLOSSARY.md). The terms below are the ones these documents lean on.

- **Foundry:** the Solidity toolkit: `forge test` runs contract tests, `anvil` runs a local chain, `cast call` reads a contract.
- **Base Sepolia:** Base's public test network (chain 84532), where USDC comes free from Circle's faucet.
- **ACP (Agentic Commerce Protocol):** a standard shape for agent checkout sessions.
- **x402:** a way to pay over HTTP. The seller replies "402 payment required" with a price; the buyer signs a payment and retries.
- **EIP-3009:** a USDC feature that lets a holder sign a transfer that someone else submits, so the signer needs no gas.
- **MCP:** Model Context Protocol, how an AI agent discovers and calls tools.
- **Acquirer:** the merchant's side of a card payment; here, Drizzle's `network-sim` plays it.
- **Payment token:** a one-time, bounded stand-in for a card number.
- **Idempotency key:** a label on a request so sending it twice has the effect of once.
- **Reconciler:** a background job that finds half-finished work and completes or undoes it.

## 7. Changelog

| Date | Change |
| --- | --- |
| 2026-12-04 | File created from the repo's ADRs and private spec, and the ecosystem review. |
| 2026-12-04 | Synced with ADRs 0007 and 0008 and `docs/acceptance.md`, which landed after the file was created. |
| 2026-12-04 | Sprint 1 decisions (pickforme, confirmed): ADRs 0009 to 0011. |
| 2026-12-05 | Task S1.1 (foundations): ADR 0012, layout and state updated for the server, Compose, Makefile and CI that now exist. |
| 2026-12-05 | Task S1.2 (catalog): ADRs 0018 and 0019, the ADR 0012 row's goose entry, layout and state updated for the products table, seed file, products API and migrate-at-start. |
| 2026-12-05 | Task S1.3 (checkout sessions): ADRs 0013 and 0020 to 0022, the ADR 0012 row's runtime pin, the checkout-shape row now Accepted, layout and state updated for `internal/checkout`, `internal/idempotency` and `internal/clock`; the ACP field-name question is settled. |
| 2026-12-05 | Task S1.4 (acquirer and mock): ADR 0014, layout and state updated for `internal/acquirer`, `internal/acquirer/mock` and `test/contracts`. |
| 2026-12-05 | Task S1.5 (complete and orders): ADR 0023, ADR 0007 amended, layout and state updated for `internal/orders`, the HTTP acquirer client and the in-process transport. |
| 2026-12-05 | Task S1.6 (MCP server and merchant descriptor): ADR 0015, layout and state updated for `internal/mcp` and `GET /v1/merchant`. |
| 2026-12-05 | Task S2.2 (the 402 and verification): ADR 0017, layout and state updated for internal/x402, migration 00005 (x402 columns on payments) and the descriptor's x402 block. |
| 2026-12-05 | Task S2.3 (settle, mint and the reconciler): ADR 0024, layout and state updated for `internal/nftsale`, migration 00006 (NFT orders, x402 statuses and columns on payments), the metadata route, `SHOP3_WALLET_KEY` and `.gitleaks.toml`. |
| 2026-12-05 | Task S2.4 (sample buyer and the demo): ADR 0025, layout and state updated for `examples/buyer`, `make demo`, scenarios B1 to B3 as end-to-end tests and the P4 log scan. |
| 2026-12-05 | Task S2.5 (Base Sepolia smoke): ADR 0026, layout and state updated for `scripts/smoke-testnet.sh` and `make smoke-testnet`; log lookups bounded by `SHOP3_CHAIN_LOG_RANGE`; the buyer gained `-nft-only` and resends on 202. |
| 2026-12-05 | Task S3.3 (test hazards): ADR 0031, migration 00007 (`price_bumped` on `checkout_sessions`), layout and state updated for `internal/faults` and `GET` and `PUT /v1/faults`; a 409 on complete now carries the order. |
| 2026-12-06 | Task S3.2 (refunds and reversals): ADR 0032, migration 00008 (`capture_failed` and `refund_failed` statuses, `acquirer_failures` on `orders`), state updated for `POST /v1/orders/{id}/refund`, the reconciler's `refunding` branch and capped retries, and Ship's 409. |
| 2026-12-06 | Task S3.4 (page and published contract): ADR 0033, ADR 0016's row added to the decision log, layout and state updated for `internal/web`, `internal/ids`, `make tools` and `make gen` running `templ`, and the checkout contract test. |
| 2026-12-06 | Task S3.1 (network-sim adapter): ADR 0034, state and layout updated for `SHOP3_ACQUIRER=network-sim` and `SHOP3_ACQUIRER_URL`, the live contract mode, `scripts/live-card.sh` and `TestNetworksim_CheckoutApproved`. |
| 2026-12-07 | Task S4.1 (live checks): `TestLive_CaptureClearsOnClose` and `TestLive_RefundClearsOnNextClose` added to the live contract mode (ADR 0034); the contract test stack now serves the admin order routes. No decision changed. |
| 2026-12-07 | Docs refresh of the README and this file: the README restructured top-down with three diagrams; section 2 rewritten to the code (catalog and bag, hosted mode, deploy base, package layout, stack); the decision log extended to ADRs 0027 to 0042 with the statuses of 0029, 0036 and 0037 and the Proposed rows now Accepted; open questions reduced to those still open (acquirer copy drift, the B4 and B5 ID collision with Allowance). |
| 2026-12-07 | Both of those settled: ADR 0043 (the acquirer contract copied again from Drizzle and Pour's, byte for byte) and ADR 0044 (acceptance IDs are local to the repository). |
