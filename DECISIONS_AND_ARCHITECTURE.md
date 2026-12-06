# shop3: decisions and architecture

> **KEEP THIS FILE IN SYNC.** Update it in the same change as the thing it describes:
> - a new or changed ADR: add or edit its row in the decision log (section 3);
> - code that changes a component, flow or boundary: edit section 2;
> - a decision settled, or a new open question: move it between sections 3 and 4;
> - every edit: add a line to the changelog (section 7).
>
> If a decision here and an ADR disagree, the ADR wins and this file is wrong: fix it. Never change a recorded decision silently: supersede it with a new ADR and mark the old row "Superseded".
> Agents: do not end a task that touches a decision, a boundary or a flow without updating this file. It is how the owner keeps understanding what the agents built.

Last updated: 2026-12-05. State of the repo: governance files, the foundations (server with health endpoints, Compose, Makefile, lint, release-only CI), the catalog (products table, seed file, read-only products API), checkout sessions (create, read, update and cancel, with idempotency keys), the built-in mock acquirer, and paying and orders for goods (complete, orders, ship, a reconciler).

## 1. The ecosystem

Three portfolio systems are meant to work together as one app ecosystem:

| System | Role | Repo |
| --- | --- | --- |
| **Drizzle and Pour** | Issuer processor: real-time card authorization (Drizzle), clearing, USDC settlement and treasury (Pour) | `drizzle-and-pour` |
| **Allowance** | Spending gateway for AI agents: gives each agent a wallet and rules, pays sellers on the agent's behalf | `allowance` |
| **shop3** (this repo) | A storefront for AI agents, exposed as an MCP; sells goods by card and NFTs in USDC | `shop3` |

```text
 agent / owner client
        | MCP (alw_ key)
        v
 +-------------+  x402 (USDC) / checkout session   +---------------+
 |  Allowance  | --------------------------------> |     shop3     |
 |  gateway    |                                   |  (MCP + REST) |
 +-------------+                                   +---------------+
        | issuer API (agents, API client token)            | acquirer API (cards)
        v                                                  v
 +------------------------------------------------------------------+
 |  Drizzle and Pour: card authorization, ledger, clearing, USDC    |
 |  treasury and settlement (network-sim plays network and acquirer)|
 +------------------------------------------------------------------+
```

Who calls whom: Allowance calls shop3 and Drizzle. shop3 calls Drizzle's acquirer API only. shop3 knows nothing about Allowance, and Drizzle never calls shop3 or Allowance.

The bar for the whole ecosystem: not a production app (testnet, no clients), so security is not hardened and small edge cases can wait; it must show solid system design, scalable-systems thinking, and work with the stated properties (idempotency, atomic checks, invariants). AI agents write most of the code, so choose by outcome, not effort.

## 2. shop3 in one page

**Purpose.** A thin merchant that owns the catalog, checkout, orders and refunds. It knows nothing about agents. Its only outside connections are an acquirer (to take card payments) and a chain (for NFTs).

**Who uses it.** Any MCP client browses and starts a checkout. A card payer (such as Allowance's gateway) completes a goods session with a one-time payment token. Any x402 wallet buys an NFT. Humans get a read-only web page. An admin key covers ship, refund and fault switches.

**Goods by card.**
- About 20 clothing items, $5 to $60, priced in USD cents (`_minor`).
- Checkout follows the shape of the Agentic Commerce Protocol: `POST /checkout_sessions`, then `/{id}`, `/{id}/complete` and `/{id}/cancel`.
- Complete runs under a row lock with two dedupe keys (the `Idempotency-Key` and the session ID plus its payment attempt), so a retry cannot double-charge. The order goes `paid`, then `shipped` after a delay or the ship call; shipping sends the capture to the acquirer. Sessions expire after 15 minutes.
- The payer never sends a card number: it sends a one-time payment token (one session, one merchant, a maximum amount, a short time) issued by the payment provider the session names.

**NFTs in USDC over x402.**
- One collection of 10 generated SVG tokens, 1 to 5 USDC, priced in `_base` units.
- `POST /v1/nfts/{id}/purchase` without payment answers HTTP 402 with a `PAYMENT-REQUIRED` header. A paid request carries `PAYMENT-SIGNATURE` (a signed USDC authorization). The shop runs six ordered checks, records the payment (a unique key on payer and nonce means a payment is accepted once), settles on-chain, mints, and replies with `PAYMENT-RESPONSE` and a receipt. An optional `deliver_to` sets the recipient.
- If the mint is not confirmed within 20 seconds the reply is 202 and the reconciler finishes it.

**MCP tools** (at `/mcp`, no login): `search_products`, `get_product`, `create_checkout_session`, `update_checkout_session`, `get_checkout_session`, `get_order`. Paying is deliberately not a tool, so payment details never pass through a model.

**Other REST.** `GET /v1/products`, `GET /v1/orders/{id}`, `POST /v1/orders/{id}/ship` and `/refund` (admin), `GET /v1/merchant` (the descriptor a payer uses to pin the shop's identity: name, merchant ID, category, payment provider, x402 network, asset, pay-to address), `PUT /v1/faults`.

**Test hazards** (`PUT /v1/faults`): `injection_item` (a product with prompt-injection text), `wrong_payee`, `price_bump`, `acquirer_timeout`. They let Allowance's defences be tested against a misbehaving shop.

**Layout.** Built so far: `cmd/shop3`, `internal/config`, `internal/api` (the router, the products handlers and the checkout routes generated from `openapi.yaml`), `internal/catalog` (the seed file, validation and Postgres store), `internal/checkout` (sessions, pricing and the state machine), `internal/idempotency` (the key store and replay helper), `internal/acquirer` (the interface, an HTTP client for the contract and an in-process transport), `internal/acquirer/mock` (the built-in acquirer), `internal/orders` (the payment step, orders, shipping and the reconciler), `internal/mcp` (the six MCP tools at `/mcp`), `internal/x402` (the offer and the checks on a signed payment), `internal/clock`, `internal/db` (generated by `sqlc`), `internal/dbtest` (a migrated test database), `internal/telemetry`, `db/migrations` and `db/queries`, `deploy/compose`, `test/contracts`, `test/e2e`. `examples/buyer` (the package `examples/buyer/buyer` and the command on top of it). `internal/nftsale` (the NFT sale: recording, the `Advance` step function, the reconciler, the go-ethereum chain adapter, token metadata, and an in-memory chain for tests). `scripts/smoke-testnet.sh` (the by-hand Base Sepolia run). `internal/faults` (the four test hazard switches and the catalog and acquirer wrappers they act through). Planned: `internal/` with a `networksim` acquirer adapter, `web`; `contracts/` (Foundry: the NFT and a mock USDC).

**Stack.** Go 1.25.4, one module; PostgreSQL (`pgx` v5, `sqlc`, `goose`); the official MCP Go SDK; Chi with `oapi-codegen`; `go-ethereum`; Foundry and Anvil; OpenZeppelin ERC-721; `templ` with htmx; OpenTelemetry, Prometheus, `slog`. Money is `int64`; `_minor` (cents) and `_base` (token units) are never converted into each other.

**State.** Built: governance (README, rules, licence, ADRs 0001 to 0011, `docs/acceptance.md`) and the foundations (task S1.1): a `shop3` binary with `/healthz` and `/readyz`, config from `SHOP3_` variables, OpenTelemetry tracing and JSON logs, a Compose stack (shop and Postgres), the `make` targets, lint config, and a CI workflow that runs only on release pull requests (ADR 0006). The catalog (task S1.2): a `products` table, `internal/catalog/catalog.yaml` (20 goods and 10 NFTs, embedded and seeded on every start), and `GET /v1/products` and `GET /v1/products/{id}`; the shop migrates and seeds before it listens and exits if Postgres is unreachable (ADRs 0018 and 0019). Checkout sessions (task S1.3): `POST /checkout_sessions`, `GET`, `POST /{id}` (update) and `POST /{id}/cancel` follow ACP version 2026-04-17; a session copies each product's name and price when it is written, expires 15 minutes after its last change (decided when it is read, never by a sweeper), and every `POST` needs an `Idempotency-Key` whose reply is stored in the same transaction as the change (ADRs 0013 and 0020 to 0022). The acquirer (task S1.4): `internal/api/acquirer.openapi.yaml` is a copy of Drizzle and Pour's acquirer contract; `internal/acquirer` holds the `Acquirer` interface; with `SHOP3_ACQUIRER=mock` the shop serves all five contract operations under `/mock-acquirer` with six seeded test cards (approve, 51, 61, 57, 62 and a timeout that answers 91), storing a hash of each token and no card number (ADR 0014). Paying and orders (task S1.5): `POST /checkout_sessions/{id}/complete` charges the token through the acquirer under the session's row lock, with the payment intent written first on a second connection; a decline (91 included) keeps the session open on a new attempt, an unreachable acquirer is a 503 that is not stored; `payments` and `orders` tables; `GET /v1/orders/{id}`; `POST /v1/orders/{id}/ship` with an admin key; a 5-second reconciler finishes pending card payments and ships paid orders after `SHOP3_SHIP_DELAY`; the shop calls its mock in process (ADR 0023). The MCP server and the merchant descriptor (task S1.6): `/mcp` serves the six tools over Streamable HTTP with no login, calling the same code as REST, with an optional `idempotency_key` on create and update and no tool that pays; `GET /v1/merchant` publishes the name, merchant ID, category, provider, base URL and MCP URL (ADR 0015), and an `x402` block once the chain is configured. The NFT purchase (task S2.2): `POST /v1/nfts/{id}/purchase` answers 402 with the terms (the token's own EIP-712 name and version, read from the chain at start) and verifies a `PAYMENT-SIGNATURE` in nine ordered checks; a failed check records nothing; an accepted payment is a pending `payments` row, unique on (payer, nonce), answered 202 until settling and minting land (ADR 0017). Settling and minting (task S2.3, ADR 0024): the payment is recorded with its order in one transaction, settled with `transferWithAuthorization` from the shop wallet and minted by `ShopNFT`, then answered 200 with `PAYMENT-RESPONSE` and a receipt (or 202 after 20 seconds, and the reconciler finishes it); the same signed payment again returns the stored receipt, and for another product or address 409; `GET /v1/nfts/metadata/{tokenId}` serves a drawn SVG; NFT orders are `paid`, then `delivered` or `canceled`. The sample buyer (task S2.4, ADR 0025): `make demo` runs it against the local stack (browse over MCP, a test card, a test wallet over x402, a repeat that returns the stored receipt); scenarios B1 to B3 run through it as end-to-end tests, and P4 is the last end-to-end test, scanning the Compose logs for the secrets the run used. The Base Sepolia smoke (task S2.5, ADRs 0011 and 0026): `make smoke-testnet` is a by-hand script that deploys `ShopNFT`, runs the shop against Circle's testnet USDC and has the buyer buy one NFT; log lookups are bounded to windows a public RPC accepts. The test hazards (task S3.3, ADRs 0028 and 0031): `GET` and `PUT /v1/faults` (admin key, `Idempotency-Key`) flip four in-memory switches held by `internal/faults`; `injection_item` rewrites one product's description in a catalog wrapper, `wrong_payee` changes only the 402 offer, `price_bump` raises a session's stored total once at its first read (migration 00007 adds the marker), and `acquirer_timeout` makes the real authorization and then answers 503 once; a 409 on completing a completed session now carries its order. Designed: the full v1 spec (private), in three stages: the catalog and card path with the MCP server; NFTs over x402 with the sample buyer; then the network-sim adapter (waits on Drizzle), refunds, the web page and a published OpenAPI file.

**Integration with the other two.**
- Allowance calls shop3: reads a checkout session, completes it with a one-time token; hits the NFT purchase endpoint with an x402 payment; reads `GET /v1/merchant` to pin the shop's identity; looks up orders.
- shop3 calls Drizzle through the acquirer adapter (`SHOP3_ACQUIRER=network-sim`): authorizations, reversals, captures and refunds against `network-sim`'s acquirer API, using the shop's merchant API key, passing `traceparent` for end-to-end traces. A built-in mock acquirer serves the same contract, so shop3 runs standalone; contract tests run against the mock every task and against `network-sim` in the combined smoke test.
- The shop emits no events.

## 3. Decision log

Status: **Accepted** (an ADR exists), **Decided** (settled in the private spec or by the owner, ADR still to write), **Proposed** (not yet confirmed), **Superseded**.

"Options not picked" is filled in where the reason was recorded. "(not recorded)" means the alternative was not written down: add it when the ADR is written.

| # | Decision | Status | Options not picked | Why | Cost to change |
| --- | --- | --- | --- | --- | --- |
| ADR 0001 | Apache-2.0 licence | Accepted | MIT | Patent grant; matches Drizzle | Low |
| ADR 0002 | The design spec stays private; committed files stand alone and do not cite spec section numbers or its decision, requirement and scenario IDs | Accepted | Publish the spec | Keeps the repo readable without a private file | Low |
| ADR 0003 | Git hooks and agent setup stay local | Accepted | Commit them | Personal tooling is not part of the product | Low |
| ADR 0004 | Public repository, governance files first; CI, Makefile and Compose arrive with the step that needs them | Accepted | Scaffold everything up front | No placeholder code | Low |
| ADR 0005 | Acceptance scenario and safety property IDs are public (`docs/acceptance.md`); shop3 owns scenarios B1 to B3 and S3-1 (the card path through Drizzle and Pour) | Accepted | Keep them private | Lets docs reference test scenarios | Low |
| ADR 0006 | CI runs only on release pull requests into `main`; local checks per task; the combined `make smoke` run by hand | Accepted | CI on every PR | Saves time on a solo project | Medium: add CI later |
| ADR 0007 | The card authorization key is `<session id>:<attempt>`; `checkout_sessions` carries a `payment_attempt` counter that rises after each decline or refused token | Accepted (picked on Denton's delegation, confirmed 2026-12-04); amended by ADR 0023 (the acquirer stores no refusal; the attempt rises because the state table says so) | Keep the session ID as the key | With the session ID, a retry after a decline returned the stored decline, so a declined session could never be paid | Low |
| ADR 0008 | The card network scenario (S3-1) passes in two halves: authorization through `network-sim` first, the clearing half once Drizzle and Pour's clearing milestone exists | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | One full scenario at adapter time | The acquirer API arrives before clearing, so the full scenario cannot pass yet | Low |
| ADR 0009 | Foundry (`forge`, `anvil`, `cast`) runs from the pinned `ghcr.io/foundry-rs/foundry:v1.10.1` image, as in Drizzle and Pour; `templ` is pinned in `./bin` by `make tools` | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | Install Foundry locally; a `go tool` directive | Nothing installed globally; one Foundry version across the three repos | Low |
| ADR 0010 | Local ports on 127.0.0.1: Postgres 5434, Anvil 8547, HTTP 8082, each overridable (`SHOP3_PG_PORT`, `SHOP3_ANVIL_PORT`, `SHOP3_HTTP_PORT`); the three repos are developed in parallel | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | One shared Postgres; random host ports | The three stacks run side by side and each still runs alone | Low |
| ADR 0011 | A by-hand Base Sepolia smoke test (task S2.5, `make smoke-testnet`) with Circle's testnet USDC and faucet-funded test wallets | Accepted (picked on Denton's delegation, confirmed 2026-12-04) | Wait for Drizzle and Pour's demo milestone; run it in CI | Proves early that switching chains is configuration only | Low |
| ADR 0012 | Go libraries, tools and container images: pgx with sqlc, goose (CLI for writing migrations; the library runs them at start, ADR 0018), Chi, oapi-codegen (runtime pinned at v1.8.0 by ADR 0020), testcontainers-go, golangci-lint, OpenTelemetry; Postgres 18.7, Go 1.25.4 and Alpine 3.22.2 images; tools in `./bin` by `make tools` | Accepted (picked on Denton's delegation) | An ORM; golang-migrate or Atlas; `ServeMux` or a heavier framework; hand-written handlers; a Compose database for integration tests | One toolchain across the three repos; typed SQL; tests with their own databases | Low |
| ADR 0018 | Migrations are embedded in the binary and applied by the shop at start with the goose library v3.27.0 through `pgx/v5/stdlib` under goose's session lock; amends ADR 0012. The shop exits at start if Postgres is unreachable | Accepted (picked on Denton's delegation) | goose CLI in the image with an entrypoint script; a one-shot migrate container; a hand-written runner; moving the module to Go 1.26 | One path for the binary and the tests, no tools in the image, and v3.27.0 builds on Go 1.25.4 | Low |
| ADR 0019 | The catalog is an embedded YAML seed file (`go.yaml.in/yaml/v3` v3.0.5), product IDs are its slugs, seeding on every start upserts, deactivates dropped products and never deletes; `GET /v1/products` filters by `q`, `kind`, `max_price_minor`, `max_price_base`; errors are `{error, message}`; no pagination | Accepted (picked on Denton's delegation) | JSON seed file; other YAML libraries; seeding only an empty table; deleting dropped products; one `max_price` whose unit depends on `kind`; full-text search; a runtime file path | A fixed 30-product catalog needs no admin tooling, and a price filter per unit never compares cents with USDC | Low |
| ADR 0013 | Checkout sessions follow ACP version 2026-04-17 as published (not the 2025-09-29 shape the early notes sketch); `internal/api/openapi.yaml` is a hand-written OpenAPI 3.0.3 subset; an unknown product, an NFT or an empty list is a 201 with a message, and a second cancel is 200 | Accepted (picked on delegation; flagged for Denton's review) | The 2025-09-29 shape; the old shape with the new version header; copying the published 3.1 file | Agents built for the current version are not refused, and the header tells the truth | Medium: a later ACP release means editing the file, the wire mapping and their tests |
| ADR 0020 | REST code is generated from `openapi.yaml` with `oapi-codegen` v2.9.0 (models and chi-server, no strict server), runtime v1.8.0, `google/uuid` v1.6.0 now direct | Accepted (picked on Denton's delegation) | Runtime v1.9.1 with the module on Go 1.26; strict server; hand-written handlers | The module stays on Go 1.25.4 like the other two repos, and the contract file and code cannot drift | Medium: needs a Go 1.26 decision for all three repos |
| ADR 0021 | Idempotency keys: table `idempotency` keyed by caller, route and key; claim first, run the change and store the reply in one transaction; only 2xx replies are kept; the same key with another body is 422 | Accepted (picked on Denton's delegation) | A middleware that stores replies after the handler; an advisory lock per key; a pending marker with 409; scope by route pattern | A crash cannot repeat a change, and a concurrent duplicate waits for the real reply; amended by ADR 0014 (the mock deletes an expired token request's stored reply) and ADR 0023 (`complete` uses an HMAC fingerprint and writes its payment intent on a second connection) | Medium |
| ADR 0022 | Checkout session storage: one table with the lines as jsonb copied from the catalog, `cs_` plus UUIDv7 IDs, a pure state machine, expiry decided at read time by one function, `SHOP3_API_KEYS`, merchant ID and acquirer from config | Accepted (picked on Denton's delegation) | A sweeper that marks expired sessions; rewriting the row on read; UUID keys with a prefix added on output; a separate line-items table | No second moving part, a read never writes, and a later catalog change cannot alter a session | Medium |
| ADR 0014 | The acquirer is a Go interface over one HTTP contract (a copy of Drizzle and Pour's); the built-in mock serves all five operations under `/mock-acquirer` with six seeded test cards, keeps a token hash and never a card number, and reuses the idempotency store with the contract's rules (per merchant and operation, decline and 91 stored, refusals not); kin-openapi v0.153.0 is a test-only dependency | Accepted (picked on Denton's delegation) | An adapter for the mock in this task; serving only the operations `network-sim` serves first; a `card` column holding the number; hand-written schema checks or `pb33f/libopenapi` instead of kin-openapi; an in-memory mock; a timeout card that sleeps | The shop runs with nothing else installed and a payer cannot tell the mock from `network-sim` | Medium: a contract change in Drizzle and Pour means copying the file again |
| ADR 0023 | `complete` runs on the idempotency claim's transaction under the session row lock; the payment intent is written first on a second connection (no foreign key); a gate of half the pool's connections keeps payment units from starving one another, and the intent write has a deadline so queued updates cannot hold it forever; the shop calls its mock in process through one HTTP client; any decline (91 too) raises the attempt, a transport failure is an unstored 503; the token is kept only while the outcome is unknown; the fingerprint is an HMAC; the reconciler ticks every 5 seconds; `SHOP3_PUBLIC_URL` | Accepted (picked on Denton's delegation) | The intent inside the claim transaction; the token in `idempotency`; a timeout as a decline; a 30-second tick; a separate pool or loopback HTTP for the mock | A crash after authorization finishes on restart without charging twice, a retry after a decline is never stuck on a stored 91, and a starved pool ends in a rollback, not a hang | Medium |
| ADR 0015 | The official MCP Go SDK v1.9.0 over Streamable HTTP, stateless with JSON replies; six tools that call the services, not REST, and share REST's bodies; paying is not a tool; create and update take an optional `idempotency_key` that must be a random UUID, run through the ADR 0021 claim; the merchant descriptor leaves out its `x402` block until the NFT route exists; `SHOP3_MERCHANT_NAME` and `SHOP3_MCC` | Accepted (picked on Denton's delegation) | Another MCP library or hand-written JSON-RPC; a stateful server; tools calling REST over loopback; a required key; any guessable key in the shared scope; a key derived from the request or its content; a placeholder `x402` block | One code path for REST and MCP, a client that cannot make a key can still shop, and the descriptor never publishes values the shop does not use | Low |
| ADR 0017 | x402 v2 exact scheme written in this repo: the 402 offer reads the token's EIP-712 name and version from the chain at start; nine checks in a fixed order with the protocol's error codes; a malformed header is 400; the last check is `insert ... on conflict do nothing` on a unique (payer, nonce), stored lower-case; interim 202 until settling exists (replaced by ADR 0024); go-ethereum v1.17.11 | Accepted (picked on Denton's delegation) | A library or hosted facilitator; `apitypes.TypedData`; a select before the insert; 402 for a malformed header; making the order now | Each check is visible and testable alone, and one signed payment is accepted once even under concurrent copies | Medium |
| ADR 0024 | Settle, mint and the reconciler: `advance(payment)` is the one step function the request and the reconciler share, and the chain (`authorizationState`, `tokenOfPayment`) is the lock, with an in-process claim instead of leases; no database transaction or connection is held across a chain call; a 20 second budget then 202; a repeat returns the stored receipt (the window-free signature check reaches it after the window closed), another product or address is 409; a payment within 15 seconds of its `validBefore` is not sent, and is failed only once the chain's head is past it; a settlement failure is 402 with the published reason and `PAYMENT-RESPONSE` `success: false`; the signed authorization is stored only while the payment is pending; `SHOP3_WALLET_KEY` and `SHOP3_NFT_ADDRESS`, with Anvil's public account 3 key allowed by one `.gitleaks.toml` entry | Accepted (picked on Denton's delegation) | A lease column; advisory locks; holding the row lock across the chain call; storing a transaction hash before broadcast; failing a payment on any revert | The chain already says what happened, so nothing else needs to be the truth, and a crash or a second process cannot double a step | Medium |
| ADR 0025 | The sample buyer is a Go package (`examples/buyer/buyer`) that imports nothing from the shop and signs with `go-ethereum` `apitypes`; it refuses an offer that differs from the descriptor or the catalog price; `make demo` is `make up` plus the buyer and leaves the stack up; P4 is the last end-to-end test, scanning the Compose logs for the secrets the run used | Accepted (picked on Denton's delegation) | A `main`-only buyer run as a subprocess; reusing `internal/x402` to sign; a Makefile grep; a scan in `TestMain` | A separate signer cross-checks the shop's digest, and a named test is visible and knows the run's random secrets | Low |
| ADR 0026 | `make smoke-testnet` is a script run by hand with everything from the environment; log lookups walk back from the head in windows of `SHOP3_CHAIN_LOG_RANGE` blocks (Base's public RPC allows 200); the buyer resends the same payment while the shop answers 202. Amends ADR 0011's "no code path" consequence | Accepted (picked on Denton's delegation) | The shop in Compose against the testnet; one fixed window; a lookup from ShopNFT's deploy block | The first version filtered from block 0, which a public node refuses | Low |
| ADR 0031 | The hazard switches: `PUT /v1/faults` is a partial update of four booleans, applied only after its idempotency claim commits and never on a replay; routes are mounted from the order routes with no router signature change; `price_bump` acts in a separate session read with a marker column (migration 00007) and `skip locked`, and an update drops the bump but keeps the marker; `acquirer_timeout` is used up by the call it hits. Settles what ADR 0028 left open | Accepted (picked on Denton's delegation) | A new router argument; a PUT with no key; a full-replace body; applying inside the claim; waiting for the row lock; resetting the marker on update | Memory is not rolled back by a claim; a read must not queue behind a payment; the 25 router callers stay as they are | Low |
| Merchants | The shop stands alone: it knows nothing about Allowance or agents | Decided | Build agent-specific hooks into the shop | Any buyer works; the shop is a realistic outside merchant | High |
| Two payment paths | Goods by card, NFTs in USDC over x402 | Decided | Card only; crypto only | Exercises both of the ecosystem's payment paths | High |
| Checkout shape | Card checkout follows the Agentic Commerce Protocol's shape | Accepted (ADR 0013: ACP 2026-04-17; flagged for review) | A custom API | Real agents already speak it | Medium |
| x402 | x402 v2, exact scheme; verify-and-settle written in this repo | Decided | A hosted facilitator | Shows the full flow and works offline on Anvil | Medium |
| Acquirer connection | The shop connects through Drizzle's acquirer API; payment tokens are issued to the payer, never the shop | Decided | The shop talks ISO 8583 directly | The shop never sees a card number | High |
| Delivery | An NFT goes to `deliver_to` if given, else to the payer | Decided (changed once) | Always to the payer | Lets an agent buy for its owner | Low |
| Name | The project is called Shop3 | Decided | (not recorded) | | Low |
| Acquirer interface | An acquirer interface with a `network-sim` adapter and a mock | Proposed | Only the `network-sim` adapter | Standalone runs and fast contract tests | Medium |
| Verify and settle | The shop runs its own x402 verify-and-settle | Proposed (its open question is marked done) | An external facilitator | Self-contained | Medium |
| Language | Go everywhere, one module on Go 1.25.4 | Accepted (ADR 0012) | Another language for the shop | One toolchain; matches the other two | Medium |
| MCP SDK | The official MCP Go SDK | Proposed | Another SDK or a hand-written server | Official and maintained | Medium |
| NFT contract | A plain ERC-721 with shop-only mint, on Anvil and Base Sepolia | Proposed | A custom token | Simple and well understood | Medium |
| Money | `int64` only; cents and token base units are never converted | Decided | Floats; one shared unit | Exact arithmetic | High |
| Intent first | Write the intent row before any outside effect; every POST takes an idempotency key | Decided | Effect first, record after | A crash cannot lose or duplicate a charge | High |
| Card numbers | Never stored | Decided | Store synthetic numbers | Keeps the rule true everywhere | Medium |
| Branches | `main` moves only by a release merge from `dev`; `sandbox` is never merged | Decided | Work on `main` | Same flow as Drizzle | Low |

## 4. Open questions and pending decisions

- ACP field names were checked against the published 2026-04-17 schema when the checkout sessions were built (settled by ADR 0013); the README lists the ACP parts the shop leaves out. Denton still reviews that pick.
- Hosted demo: open or keyed? Waits on a hosting decision.
- Spec privacy: stays private until the owner decides otherwise.
- Each Proposed row above needs a yes and an ADR before its task (the libraries ADR, 0012, is written).
- Allowance's card checkout depends on shop3's checkout, MCP and acquirer adapter, and on Drizzle's acquirer API.

## 5. Risks

- The x402 signed payment is not bound to the delivery address, so it must travel over TLS.
- One wallet, one process, no stock levels (accepted for a demo).
- Combined-stack freshness depends on a manual smoke test (ADR 0006).
- Hooks and the secret scan are local only (ADR 0003).
- Three repos compete with Drizzle's core for time.
- The private spec and the public docs can drift.

## 6. Glossary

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
