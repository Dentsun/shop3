# Shop3

A storefront built for AI agents: goods by card, NFTs in USDC over x402.

> ⚠️ **Testnet and local only.** Not for mainnet or real money. Built as a personal experiment: everything runs locally on Anvil and simulated networks today; live testnet deployment is the next phase.

## What it is

Shop3 sells clothing and cat NFTs to AI agents and to people. An MCP client can browse the catalog and open a checkout session. A card pays for clothing in US dollars through a one-time payment token, never a card number. An x402 wallet buys NFTs in USDC: it signs a transfer, the shop settles it on the chain and mints the token. The shop knows nothing about the agent or the gateway behind it. Its only outside connections are an acquirer, which takes the card payments, and a chain.

## Capabilities

- **A catalog of 33 goods and 32 cat NFTs**, every product with a picture. Goods are priced in USD cents and NFTs in USDC base units. The two units are never converted into each other.
- **Checkout sessions** shaped after the [Agentic Commerce Protocol](https://github.com/agentic-commerce-protocol/agentic-commerce-protocol), over REST and over MCP (six tools: search, product, create, update and read a session, read an order).
- **Card payments by one-time token.** The card goes from the browser to the acquirer; the shop receives only the token. The shop's own API never accepts a card number.
- **A shipping address is required for goods.** A session of goods stays not ready for payment until it has one. The order copies the buyer and the address, and the order page shows "Ship to".
- **Orders that ship and settle.** A paid order ships by itself after a delay, or when an admin calls ship. With Drizzle's simulated network as the acquirer, the acquirer pays the shop's wallet once the closed day's money is ten blocks deep, and the order page shows "Paid out" with the day's payout amount, its date and the transfer hash.
- **Refunds.** A paid order's authorization is reversed. A shipped order is refunded in full.
- **NFTs over x402.** A signed USDC payment buys one cat NFT: the shop checks the payment, settles it on the chain and mints the token to the buyer or to a named address. Daily mint limits and a gas cap apply.
- **Safe repeats.** Every POST takes an idempotency key. Paying a session twice, or sending one signed payment many times at once, makes one order and one token.
- **A reconciler** that finishes what a crash or a timeout left open, by asking the acquirer or the chain what happened.
- **Web pages for people.** A front page with an anonymous live list of recent orders (kind, status, total and time, with no order ID and no link), a shop grid with sorting, product pages, a bag and an order page, in one design that loads nothing from another origin.
- **Two acquirers.** A built-in mock with six test cards, and Drizzle's network-sim.
- **Test switches** that make the shop misbehave on purpose, so a buyer's defences can be tested: a prompt injection in a description, a wrong payee, a price bump and an acquirer timeout.
- **A sample buyer** that shops the way an agent would, and browser, integration and end-to-end test suites.
- **Hosted mode** with rate limits, a purge job and a Kubernetes base. It refuses to start on any development default. The by-hand Base Sepolia smoke test is the only testnet run so far.

## How it works

One Go process serves the pages, the REST and MCP routes and the NFT purchase route. It keeps its state in PostgreSQL and talks to one acquirer and one chain.

```mermaid
flowchart LR
    agent["AI agent<br/>MCP client, REST or x402 wallet"]
    browser["Person's browser<br/>shop pages and Bag page"]
    subgraph shop ["shop3 process"]
        web["internal/web<br/>pages and bag"]
        api["internal/api and internal/mcp<br/>REST, /mcp and purchase routes"]
        orders["internal/orders<br/>checkout payments and orders"]
        nfts["internal/nftsale and internal/x402<br/>NFT sales"]
        acq["internal/acquirer<br/>one acquirer interface"]
        mock["built-in mock<br/>served at /mock-acquirer"]
    end
    db[("PostgreSQL")]
    netsim["Drizzle network-sim<br/>acquirer API"]
    chain["EVM chain<br/>MockUSDC and ShopNFT"]

    agent --> api
    browser --> web
    web --> api
    api --> orders
    api --> nfts
    orders --> acq
    acq -->|"SHOP3_ACQUIRER=mock"| mock
    acq -->|"SHOP3_ACQUIRER=network-sim"| netsim
    browser -.->|"card, mock"| mock
    browser -.->|"card, network-sim"| netsim
    orders --> db
    nfts --> db
    nfts -->|"settle and mint"| chain
```

**A card checkout.** The buyer opens a session and sets the buyer and the address. The acquirer swaps the card for a one-time token. The shop locks the session, writes the payment intent first, then authorizes under a key made from the session and the attempt. After a delay the shop captures, and later the acquirer's payout settles the order.

```mermaid
sequenceDiagram
    participant Agent as Agent or buyer
    participant Shop as shop3
    participant Acq as Acquirer

    Agent->>Shop: POST /checkout_sessions with Idempotency-Key
    Shop-->>Agent: 201 session, prices copied from the catalog, not_ready_for_payment
    Agent->>Shop: POST /checkout_sessions/ID with buyer and fulfillment_details
    Shop-->>Agent: 200 session, ready_for_payment
    Agent->>Acq: payment_tokens, card and session total
    Acq-->>Agent: one-time token
    Agent->>Shop: POST /checkout_sessions/ID/complete with token
    Note over Shop: session row locked, payment intent stored
    Shop->>Acq: authorizations, keyed by session and attempt
    alt approved
        Acq-->>Shop: approved, lifecycle ID
        Note over Shop: order paid, session completed
        Shop-->>Agent: 200 session, order and payment result
    else declined
        Acq-->>Shop: declined, response code
        Shop-->>Agent: 200 session still open for a new token
    end
    Note over Shop: after SHOP3_SHIP_DELAY, or when an admin calls ship
    Shop->>Acq: captures, keyed by order ID
    Acq-->>Shop: captured
    Note over Shop: order shipped
    Note over Acq: Drizzle closes the day, then pays the shop's wallet
    Shop->>Acq: GET payouts, from the shipped orders' dates
    Acq-->>Shop: confirmed payouts with capture lifecycle IDs and the transfer hash
    Note over Shop: orders settled once, with the payout's date, amount and hash
```

**An NFT purchase over x402.** The buyer asks, gets a 402 with the price and the shop's wallet, signs an EIP-3009 authorization and repeats the request. The shop records the payment and the order in one transaction, then settles on the chain and mints.

```mermaid
sequenceDiagram
    participant Buyer as x402 buyer
    participant Shop as shop3
    participant Chain as EVM chain

    Buyer->>Shop: POST /v1/nfts/cat-02/purchase with no payment
    Shop-->>Buyer: 402 with PAYMENT-REQUIRED offer, or 409 sold_out_today at the daily cap
    Note over Buyer: signs an EIP-3009 authorization for the price to the shop wallet
    Buyer->>Shop: POST purchase with PAYMENT-SIGNATURE
    Note over Shop: checks the payment, then under the daily mint limits records payment and order in one transaction (409 sold_out_today at a cap)
    Shop->>Chain: transferWithAuthorization, USDC to the shop wallet
    Chain-->>Shop: settled
    Shop->>Chain: mint, ShopNFT token to the buyer
    Chain-->>Shop: minted, token ID
    Shop-->>Buyer: 200 with PAYMENT-RESPONSE and receipt
```

Four rules run through all of it:

- **Exact money.** Goods are `int64` cents and NFTs are `int64` USDC base units. Nothing is a float.
- **Repeats are safe.** The same idempotency key, or the same signed payment, has one effect.
- **Intent before effect.** The shop records what it is about to do, then calls the acquirer or the chain with a key they can dedupe on.
- **Paying is not an MCP tool.** The payer's card goes to the acquirer, so a card number, a token or a signed payment never passes through a model.

The rules behind each step, and the session states, are in [docs/reference.md](docs/reference.md#how-a-checkout-runs).

## Quick start

You need Docker, Go 1.25.4, GNU Make and bash.

```sh
git clone https://github.com/Dentsun/shop3 && cd shop3
make up      # shop, Postgres and Anvil in Docker; deploys the contracts; waits until all are healthy
make demo    # a sample buyer: browses, pays by test card, buys an NFT over x402, repeats the payment
make down    # stops the stack and removes its data
```

- `make up` ends by printing the contract addresses. The storefront is then at `http://localhost:8082`: the front page, `/shop` for the catalog and `/bag` to pay by card.
- `make demo` prints each step of the buyer: the MCP search, the card payment, the 402 offer, the signed payment and the repeat that returns the same receipt. It leaves the stack running, so you can read the orders in the browser.
- To pay by hand, put a product in the bag, save a shipping address and use the test card `4000000000000002` with any future expiry. `4000000000000010` is declined.
- `make test` runs the unit tests and `make test-ui` the browser tests. [docs/development.md](docs/development.md) has the demo script, the tests and the tools.

## Part of a three-project ecosystem

Each project runs alone. Connecting them is configuration.

| Project | Role |
| --- | --- |
| [`drizzle-and-pour`](https://github.com/Dentsun/drizzle-and-pour) | Stablecoin-settled card issuer processor. Drizzle is real-time authorization; Pour is clearing, settlement, treasury and reconciliation. Its simulated network is the acquirer Shop3 can charge cards through |
| [`allowance`](https://github.com/Dentsun/allowance) | Spending gateway for AI agents. Each agent gets its own USDC wallet for x402 sellers, and connecting an issuer adds a card. It pays Shop3 with checkout sessions and x402 |
| `shop3` (this repo) | The storefront: goods by card through checkout sessions, NFTs in USDC over x402 |

Shop3 never calls Allowance, and an MCP client can shop here directly without it. [How the three connect](docs/development.md#how-the-three-repos-connect).

## Documentation

- [docs/reference.md](docs/reference.md): the checkout flow in detail, the catalog, the checkout and order API, the MCP tools, the pages and the bag, the acquirers, NFTs over x402 and every configuration variable.
- [docs/development.md](docs/development.md): the demo script, the test switches, the sample buyer, the contracts, hosted mode, and the tests and tools.
- [docs/acceptance.md](docs/acceptance.md): the acceptance scenarios and the safety properties, with the tests that prove them.
- [docs/adr/](docs/adr/README.md): the recorded decisions.
- [DECISIONS_AND_ARCHITECTURE.md](DECISIONS_AND_ARCHITECTURE.md): how the parts fit. [GLOSSARY.md](GLOSSARY.md) defines the terms.
- [AGENTS.md](AGENTS.md): the rules every change follows.
- [contracts/README.md](contracts/README.md) and [deploy/k8s/shop3/README.md](deploy/k8s/shop3/README.md): the contracts and the hosted deploy.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
