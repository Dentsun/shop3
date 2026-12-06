# Shop3

A storefront built for AI agents. Any MCP client can browse it and start a checkout, any card can pay for goods through its acquirer, and any x402 wallet can buy its NFTs. It knows nothing about any agent gateway or card issuer: its only outside connections are an acquirer and a chain.

> Status: foundations only. The server runs with health endpoints; the catalog, checkout and payments are not built yet. Testnet only, no real cards or money.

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
| `make gen`, `make check-gen` | Run the code generators, or fail if they would change a file (none are configured yet) |
| `make lint` | Lints the code |
| `make test` | Unit tests (`RACE=1` adds the race detector) |
| `make test-int` | Integration tests, each with its own Postgres container |
| `make test-e2e` | Starts its own stack (project `shop3-e2e`), runs the end-to-end tests, stops it again. Stop the `make up` stack first: the ports are the same |

The shop answers on `127.0.0.1:8082`: `GET /healthz` says the process is up, and `GET /readyz` also checks Postgres. Postgres is published on `127.0.0.1:5434`. Compose publishes both on localhost only (the binary itself listens on all interfaces).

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
