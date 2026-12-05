# Shop3

A storefront built for AI agents. Any MCP client can browse it and start a checkout, any card can pay for goods through its acquirer, and any x402 wallet can buy its NFTs. It knows nothing about any agent gateway or card issuer: its only outside connections are an acquirer and a chain.

> Status: repository skeleton. The design is written; no service code yet. Testnet only, no real cards or money.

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

## Repository rules

See [AGENTS.md](AGENTS.md) for the rules every change follows and [docs/adr/](docs/adr/) for the recorded decisions.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
