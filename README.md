# Shop3

A storefront built for AI agents. Any MCP client can browse it and start a checkout, any card can pay for goods through its acquirer, and any x402 wallet can buy its NFTs. It knows nothing about any agent gateway or card issuer: its only outside connections are an acquirer and a chain.

> Status: foundations, the catalog, checkout sessions and the built-in mock acquirer. The server runs with health endpoints, a read-only products API, checkout sessions (create, read, update, cancel) and the mock acquirer under `/mock-acquirer`; paying and orders are not built yet. Testnet only, no real cards or money.

## What it will sell

| It sells | Priced in | Paid by | Through |
| --- | --- | --- | --- |
| Goods (about 20 items of clothing) | USD | Card, as a one-time payment token | Checkout sessions shaped after the Agentic Commerce Protocol |
| NFTs (one collection) | USDC | A signed USDC authorization | x402 on the purchase URL |

The shop never sees a card number. A built-in mock acquirer and a local chain are enough to run every flow.

## Part of a three-repo project

| Repo | Role |
| --- | --- |
| [`drizzle-and-pour`](https://github.com/Dentsun/drizzle-and-pour) | A card issuer processor. Its simulated card network can act as this shop's acquirer |
| [`allowance`](https://github.com/Dentsun/allowance) | An agent spending gateway that can pay this shop with a card or a wallet |
| `shop3` (this repo) | The storefront |

Each repo runs alone. Connecting them is configuration.

## Run it locally

Prerequisites: Go 1.25.4, Docker, GNU Make and bash. `make tools` downloads Go 1.26 to build `sqlc`, `goose` and `oapi-codegen`, so it fails under `GOTOOLCHAIN=local`.

| Command | What it does |
| --- | --- |
| `make up` | Builds the shop and starts it with Postgres in Docker, and waits until both are healthy |
| `make down` | Stops the stack and removes its data |
| `make tools` | Installs `sqlc`, `goose`, `oapi-codegen` and `golangci-lint` into `./bin` |
| `make gen`, `make check-gen` | Run the code generators (`sqlc` and `oapi-codegen`), or fail if they would change a file |
| `make lint` | Lints the code |
| `make test` | Unit tests (`RACE=1` adds the race detector) |
| `make test-int` | Integration tests, each with its own Postgres container |
| `make test-e2e` | Starts its own stack (project `shop3-e2e`), runs the end-to-end tests, stops it again. Stop the `make up` stack first: the ports are the same |

The shop answers on `127.0.0.1:8082`: `GET /healthz` says the process is up, and `GET /readyz` also checks Postgres. Postgres is published on `127.0.0.1:5434`. Compose publishes both on localhost only (the binary itself listens on all interfaces).

The shop migrates its database and seeds the catalog before it listens, so it exits with an error when Postgres is unreachable at start (`/readyz` still follows Postgres afterwards).

## The catalog

The catalog is 20 clothing goods (priced in USD cents, `price_minor`) and 10 NFTs (priced in USDC base units, `price_base`; USDC has six decimals). It lives in [`internal/catalog/catalog.yaml`](internal/catalog/catalog.yaml), is compiled into the binary and is loaded on every start: new products are added, changed ones are updated, and products dropped from the file become inactive (never deleted). To change the catalog, edit the file and rebuild; an invalid or empty file stops the start. Never reuse a product ID for a different product.

| Endpoint | What it returns |
| --- | --- |
| `GET /v1/products` | `{"products":[...]}`, goods first and then NFTs, each by name. Never paginated |
| `GET /v1/products/{id}` | One product, or 404 |

`GET /v1/products` parameters, all optional:

| Parameter | Meaning |
| --- | --- |
| `q` | Search text, at most 100 characters. Every word must appear (any case) in the name, description or category |
| `kind` | `goods` or `nft` |
| `max_price_minor` | Goods priced at or under this many cents. NFTs never match |
| `max_price_base` | NFTs priced at or under this many USDC base units. Goods never match |

The two price filters cannot be combined, and each conflicts with the other kind. Contradictory or malformed parameters are 400 with a body like `{"error":"invalid_request","message":"..."}`.

```sh
curl 'http://127.0.0.1:8082/v1/products?q=tee&max_price_minor=3500'
# {"products":[{"id":"tee-black-l","kind":"goods","name":"Black Tee (L)","description":"Plain black cotton tee, large.","category":"tees","price_minor":3500,"currency":"usd"}, ...]}
```

## Checkout sessions

Goods are bought through checkout sessions that follow the [Agentic Commerce Protocol](https://github.com/agentic-commerce-protocol/agentic-commerce-protocol) version 2026-04-17 (ADR 0013). The contract is [`internal/api/openapi.yaml`](internal/api/openapi.yaml), a subset of the published schema, and `make gen` generates the server code from it. Paying (`complete`) and orders are not built yet.

| Endpoint | Does |
| --- | --- |
| `POST /checkout_sessions` | Creates a session from `line_items: [{id, quantity?}]`. 201 |
| `GET /checkout_sessions/{id}` | Reads it. A session 15 minutes past its last change reads `canceled` |
| `POST /checkout_sessions/{id}` | Replaces its items and restarts the 15 minutes. 409 once the session is completed, canceled or expired |
| `POST /checkout_sessions/{id}/cancel` | Cancels it. Canceling a canceled session is 200; a completed one is 405 |

Every request needs `API-Version: 2026-04-17`. Every `POST` needs an `Idempotency-Key` of 1 to 255 characters (ADR 0021): the same key with the same body replays the first reply (with `Idempotent-Replayed: true`), even when requests arrive together, and the same key with another body is 422. `Authorization: Bearer <key>` is required only when `SHOP3_API_KEYS` is set. A request item's price and name come from the catalog and are copied into the session, so a later catalog change never alters an open session. An unknown product, an NFT or an empty list makes a `not_ready_for_payment` session with a message that says why. Errors on these routes are ACP's `{type, code, message, param?}`.

```sh
curl -X POST http://127.0.0.1:8082/checkout_sessions \
  -H 'API-Version: 2026-04-17' -H 'Idempotency-Key: demo-1' \
  -d '{"line_items":[{"id":"tee-black-m","quantity":2}]}'
```

ACP parts the shop leaves out: buyer details, fulfillment details, options and groups, discounts and coupons, affiliate attribution, interventions and authentication, marketing consent, quotes, `presentment_currency`, `links` and `continue_url` (the lists that ACP requires are always empty), webhooks and the product feed. The shop adds one thing: an optional `quantity` on a request item. It answers 201 with a message for an unknown product where ACP's example answers 400, and 200 for a second cancel where ACP says 405.

## The mock acquirer

With `SHOP3_ACQUIRER=mock` (the default) the shop serves an acquirer under `/mock-acquirer`, so it runs with nothing else installed. The contract is [`internal/api/acquirer.openapi.yaml`](internal/api/acquirer.openapi.yaml), a copy of the one in `drizzle-and-pour` (ADR 0014). Five POST operations: `/mock-acquirer/v1/acquirer/payment_tokens` (the payer swaps a card for a one-time token; no key), then `authorizations`, `reversals`, `captures` and `refunds` (the shop, with `Authorization: Bearer <SHOP3_ACQUIRER_API_KEY>`). Every call needs an `Idempotency-Key`. Amounts are cents (`amount_minor`) and the currency is uppercase.

Test cards, one per rule. A decline is `200` with `approved: false`; a refused token is `422 token_rejected`.

| Card number | Authorization answers |
| --- | --- |
| `4000000000000002` | Approved, `00`, with an approval code |
| `4000000000000010` | Declined, `51` insufficient funds |
| `4000000000000028` | Declined, `61` over limit |
| `4000000000000036` | Declined, `57` not permitted |
| `4000000000000044` | Declined, `62` restricted |
| `4000000000000051` | Declined, `91`: the issuer never answered. Replied at once and stored under the key, so a repeat gets `91` again |

Any other card number is `422 invalid_card`. The mock keeps no card number. The token table holds only a hash of the token; the stored reply used for repeats holds the token until it expires, and the next token request deletes it.

## Configuration

Configuration is by environment variable; [env.example](env.example) lists them:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SHOP3_DATABASE_URL` | `postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable` | Postgres connection URL |
| `SHOP3_HTTP_PORT` | `8082` | Port the shop listens on, and the host port Compose publishes |
| `SHOP3_PG_PORT` | `5434` | Host port Compose publishes Postgres on (Compose only) |
| `SHOP3_API_KEYS` | empty | Comma-separated bearer keys for the checkout routes. Empty leaves them open to any agent |
| `SHOP3_MERCHANT_ID` | `SHOP30000000001` | The shop's merchant ID, 1 to 15 characters, published in each session |
| `SHOP3_ACQUIRER` | `mock` | `mock` or `network-sim`; published in each session as the payment provider |
| `SHOP3_ACQUIRER_API_KEY` | a development value | The shop's merchant API key at the acquirer. The mock accepts it. Never logged |

The standard `OTEL_EXPORTER_OTLP_ENDPOINT` is honoured: traces are exported only when it is set.

CI runs only on release pull requests into `main`, so each task is checked locally.

## Repository rules

See [AGENTS.md](AGENTS.md) for the rules every change follows and [docs/adr/](docs/adr/) for the recorded decisions.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
