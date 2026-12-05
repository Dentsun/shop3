# Shop3

A storefront built for AI agents. Any MCP client can browse it and start a checkout, any card can pay for goods through its acquirer, and any x402 wallet can buy its NFTs. It knows nothing about any agent gateway or card issuer: its only outside connections are an acquirer and a chain.

> Status: foundations and the catalog. The server runs with health endpoints and a read-only products API; checkout and payments are not built yet. Testnet only, no real cards or money.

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
| `make gen`, `make check-gen` | Run the code generators (`sqlc` now), or fail if they would change a file |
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

## Configuration

Configuration is by environment variable; [env.example](env.example) lists them:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SHOP3_DATABASE_URL` | `postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable` | Postgres connection URL |
| `SHOP3_HTTP_PORT` | `8082` | Port the shop listens on, and the host port Compose publishes |
| `SHOP3_PG_PORT` | `5434` | Host port Compose publishes Postgres on (Compose only) |

The standard `OTEL_EXPORTER_OTLP_ENDPOINT` is honoured: traces are exported only when it is set.

CI runs only on release pull requests into `main`, so each task is checked locally.

## Repository rules

See [AGENTS.md](AGENTS.md) for the rules every change follows and [docs/adr/](docs/adr/) for the recorded decisions.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
