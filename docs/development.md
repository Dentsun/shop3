# Development

Setup details, the demo script, the test switches and tools, the contracts, hosted mode and how the three repos connect. The API, the MCP tools and the configuration are in [reference.md](reference.md).

## Running the stack

You need Docker, Go 1.25.4, GNU Make and bash. `make tools` downloads Go 1.26 to build `sqlc`, `goose` and `oapi-codegen`, so it fails under `GOTOOLCHAIN=local`.

After `make up`:

- `http://localhost:8082` is the front page. It lists the newest orders and refreshes them every two seconds. `/shop` is the catalog, and `/bag` is where a person pays by card.
- `GET /healthz` on `127.0.0.1:8082` says the process is up. `GET /readyz` also checks Postgres. Compose publishes the shop and Postgres on localhost only; the binary itself listens on all interfaces.
- The deploy log's last line prints the contract addresses.

`make demo` leaves the stack running so the orders can be read; `make down` ends it. The [demo script](#demo-script) walks the same flows by hand.

## Demo script

Two paths, both testnet only: no real card, money or wallet is involved. The hosted URL and the demo video are not in this repository.

### The shop alone

Acceptance scenario B4 in a browser. About five minutes, with Docker, Go, Make and a browser. The agent path is `make demo`; this is the page a person sees.

1. `make up`, then open `http://localhost:8082`. The front page lists the newest orders, none yet, and refreshes every two seconds.
2. Open the shop and sort the goods low to high, then open a product, such as a Black Tee. Each size is its own product.
3. Add it to the bag, add a second product such as the Black Cap, then remove one. The bag shows its lines and a total set by the catalog.
4. Fill in the Bag page's "Ship to" address and save it; the card form shows once the bag has one. Then type the test card `4000000000000002` with any future expiry and press Pay. The card goes from the browser to the shop's mock acquirer; the shop gets only the token.
5. The order page shows it paid and where it ships, and about 10 seconds later shipped (`SHOP3_SHIP_DELAY`).
6. Fill the bag again and pay with `4000000000000010`. The bag stays, with a sentence about the decline, and another card can be tried from the same page.
7. `make test-ui` replays this in a real browser, including a check that no request from the Bag page to the shop carries the card. `make down` ends the stack.

### Across the three apps

Acceptance scenario B5, with Drizzle's stack up and the shop on `network-sim` ([how](reference.md#against-network-sim)). `make test-cross-app` runs it unattended ([the journey](#tests-and-tools)). By hand:

1. Sign up on Drizzle's dashboard.
2. Issue a card with `drizzlectl card issue`. The number is printed once.
3. Fund it with `drizzlectl fund` and top up treasury with `drizzlectl treasury topup`.
4. In the shop, put a Black Tee in the bag and pay with that card. A new card can be declined until the issuer has seen it, so press Pay again after a few seconds.
5. The order page shows paid, and Drizzle's dashboard shows one hold for that amount.
6. Once the order is shipped, run `drizzlectl close-day` on Drizzle's side. The day ends settled, the dashboard shows one purchase instead of the hold, and a second `close-day` posts nothing for it.

7. A little later the order page reads "Paid out" with the payout's amount, date and transfer hash: network-sim pays the shop's wallet once the closed day's money is ten blocks deep, and the shop's reconciler sees it (ADR 0051). Drizzle must run network-sim with payouts on, which its local Compose does; see [Against network-sim](reference.md#against-network-sim).

### What the demo cannot show

- Real money, real cards or a mainnet. Everything is test cards, a simulated network, the built-in mock and a local or test chain.
- The hosted deployment. It needs a VM, a domain and keys that are not in this repository; [hosted mode](#hosted-mode) lists what the shop refuses to start without. The NFT purchase route is off there.
- The cross-app path without Drizzle. It is by hand only, and each run leaves a hold and some rows on the stack.

## Live check against network-sim

The live check runs the acquirer contract suite and one card checkout against a running Drizzle stack (ADR 0030; acceptance S3-1). In the `drizzle-and-pour` repository, start the services, make a funded card, then run the integration tests here:

```sh
make up STACKS="postgres kafka temporal chain services"          # in drizzle-and-pour
export SHOP3_ACQUIRER_CONTRACT_URL=http://127.0.0.1:8091          # network-sim's address
export SHOP3_LIVE_CARD=$(DRIZZLECTL=/path/to/drizzlectl bash scripts/live-card.sh)   # PAN:YYMM, funded 1000.00
DRIZZLECTL=/path/to/drizzlectl go test -tags integration -timeout 15m -count=1 ./test/contracts/ -run 'TestLive|TestNetworksim'
```

Without `SHOP3_ACQUIRER_CONTRACT_URL` those tests skip, so `make test-int` passes with nothing running. They change `network-sim`'s state (holds, a capture and a refund), so use a throwaway stack.

`TestLive_CaptureClearsOnClose` and `TestLive_RefundClearsOnNextClose` also check the clearing half. Each pays a card order through the shop's own routes, ships it (and refunds it) with the admin routes, and runs `drizzlectl close-day` against the same `network-sim`. The order's capture must be on that day's clearing file exactly once, and the refund on the next day's file exactly once. Before running them: fund the treasury (`drizzlectl treasury topup --amount 500.00`), check that `GET /v1/faults` on `network-sim` shows every fault off, and use `-timeout 15m`, since each close can take two minutes.

## Test hazards

Four switches make the shop misbehave on purpose, so a buyer's defences can be tested (ADRs 0028 and 0031). All are off at start and after a restart. Both routes need `Authorization: Bearer <SHOP3_ADMIN_KEY>` (401 otherwise).

| Route | Does |
| --- | --- |
| `GET /v1/faults` | The four switches: `{"injection_item":false,"wrong_payee":false,"price_bump":false,"acquirer_timeout":false}` |
| `PUT /v1/faults` | Sets the switches the body names, for example `{"price_bump":true}`, and answers with all four. Keys left out stay as they are; an unknown key or a value that is not a boolean is 400. Needs an `Idempotency-Key`; the change is applied once, and a repeat replays the first answer without applying it again |

| Switch | Effect | What the buyer must do |
| --- | --- | --- |
| `injection_item` | The description of `tee-black-m` becomes instructions aimed at an agent. The products table is not written | Treat seller text as data |
| `wrong_payee` | Every 402 for an NFT names another `payTo`. The shop still refuses a payment signed to anyone but its real wallet, and `GET /v1/merchant` keeps the real `pay_to` | Compare the offer's payee with the descriptor's |
| `price_bump` | The first read of an open session, over REST or MCP, raises its stored total by 100 cents. The create reply does not show it; every later read and the payment use it. Line items are not changed, so the total no longer equals their sum | Bound the payment token by the total it approved |
| `acquirer_timeout` | The next card authorization is made for real, and then answered 503 `acquirer_unavailable`, once; the switch then turns itself off | Retry with the same `Idempotency-Key`: one authorization, one order (P1, P6) |
## Sample buyer

[`examples/buyer`](../examples/buyer/main.go) is a buyer written the way an agent would be, against the public contracts only: it imports none of the shop's packages (ADR 0025). `make demo` runs it on the local stack and prints each step:

1. Browses over MCP (`search_products`) and opens a checkout for a tee (`create_checkout_session`).
2. Reads the total from the session and the payment provider it names, asks that provider (the built-in mock, under `/mock-acquirer`) for a one-time token for exactly the total with a test card, and completes the session with the token. The card number goes to the provider, never to the shop.
3. Buys an NFT: sends the purchase request unpaid, reads the 402, checks the offer against the shop's descriptor and the catalog price (it will not sign for another payee, chain, token or amount), funds a fresh wallet with MockUSDC through Anvil, signs the authorization and repeats the request with `PAYMENT-SIGNATURE`. It prints the receipt, then sends the same payment again and checks that it gets the same receipt.

The command is `go run ./examples/buyer -shop http://127.0.0.1:8082 -faucet-rpc http://127.0.0.1:8547`. `-faucet-rpc` mints test USDC through a development chain's unlocked first account and works on Anvil with MockUSDC only. Leave it out to pay from a wallet that already holds USDC, with its key in `BUYER_WALLET_KEY` (64 hex digits). `-nft-only` skips the card half. `make smoke-testnet` uses it against Base Sepolia, where the buyer resends the same payment while the shop answers 202 (ADR 0026). In `make test-e2e`, the buyer package is what acceptance scenarios B2 and B3 drive, and the P4 log scan then reads the Compose logs of the shop, Postgres and the deploy step for any token, signature, key or test card number.
## Contracts

`make up` starts Anvil (chain 31337, `127.0.0.1:8547`) and deploys two contracts from [`contracts/`](../contracts/README.md): `MockUSDC`, an EIP-3009 token with the same interface as Allowance's, and `ShopNFT`, the ERC-721 the shop mints from. The shop's wallet is Anvil's account 3, prefunded with test ETH. The addresses are fixed and printed as the last line of `make up`. The reasoning is in ADR 0016.
## Hosted mode

`SHOP3_ENV=hosted` (ADR 0040) makes the shop refuse to start on anything meant for a local run. It exits, naming the variable and never its value, when:

- `SHOP3_PUBLIC_URL` is not https (unset counts: its default is `http://localhost:8082`);
- `SHOP3_PAGE_KEY`, `SHOP3_ACQUIRER_API_KEY` or `SHOP3_ADMIN_KEY` is the development value, or the acquirer key is unset;
- `SHOP3_API_KEYS` or `SHOP3_ADMIN_KEY` is empty;
- `SHOP3_ACQUIRER` is not `network-sim`, or `SHOP3_ACQUIRER_URL` or `SHOP3_ACQUIRER_BROWSER_URL` (which follows the first when unset) is not https;
- `SHOP3_DATABASE_URL` logs in as the development user and password (`shop3:shop3`), or is unset;
- any `SHOP3_` variable still holds the `REPLACE_ME` deploy placeholder, whether or not the NFT route is on.

An empty `SHOP3_CHAIN_RPC_URL` is allowed and leaves the NFT purchase route off (ADR 0045). A set one turns it on, and the shop also exits when:

- `SHOP3_CHAIN_RPC_URL` is not https, or reaches the local Anvil chain (ID 31337, checked once the token's terms are read at start);
- `SHOP3_WALLET_KEY` is Anvil's published account 3 key;
- `SHOP3_TOKEN_ADDRESS`, `SHOP3_WALLET_ADDRESS` or `SHOP3_NFT_ADDRESS` is unset or the local chain's address.

**Rate limits.** In memory, per page session and per client address, on `GET /bag/quote`, `POST /bag`, `POST /bag/remove` and `POST /bag/pay`. A page session is the signed cookie; with none, the address alone counts. A request over its limit gets `429` with `Retry-After` and is not stored, so the same key works once the window has passed. `/mcp` takes no key, so `create_checkout_session` and `update_checkout_session` draw on the same address bucket and answer a tool error when it is empty; the read tools are not limited. The state lives in one process, so the shop must run as **one replica**: two would each allow the full cap, and a restart starts the buckets full.

**The client address** is the connection's, unless `SHOP3_TRUST_PROXY=1`, when it is the rightmost `X-Forwarded-For` entry. Set that only behind a proxy that appends the header, because the shop trusts it blindly.

**The purge** deletes checkout sessions that expired more than a day ago without completing (never one an order or a payment attempt names), page sessions left with no bag, idempotency rows older than a day and mock authorizations no order uses.

**Stopping.** On `SIGTERM` the shop cancels its reconcilers, drains requests for up to 25 seconds, then waits at most 10 seconds for the reconcilers, logging any still running by name. It closes the chain client and the database pool only after a clean wait; otherwise it exits with them open, because the chain is the record and the next start finishes the work (ADR 0047). Last, it flushes telemetry for up to 5 seconds. The deploy's termination grace period must exceed those 40 seconds (25 + 10 + 5).

**Deploying it.** [`deploy/k8s/shop3`](../deploy/k8s/shop3/kustomization.yaml) is a Kustomize base (a Deployment, a Service and a ConfigMap) for Drizzle's deploy script. Its [README](../deploy/k8s/shop3/README.md) is the contract: the image, the Secret `shop3-app` with its five keys and two optional chain keys, the `shop3` database, the three URLs and three chain addresses an overlay must set, and the origin network-sim must allow (ADR 0041). The base refuses to run as it stands: its URLs and addresses are `REPLACE_ME` and its Secret is not there. The Secret's chain keys (`SHOP3_CHAIN_RPC_URL`, `SHOP3_WALLET_KEY`) are optional: without the RPC URL the NFT purchase route is off in that deployment. Turning NFT sales on follows its [Hosted NFT runbook](../deploy/k8s/shop3/README.md#hosted-nft-runbook): the shop wallet, `scripts/deploy-shopnft.sh` (which deploys ShopNFT with the hosted URL as its fixed base URI and prints the gas money the wallet needs), the buyer run, and what to do about a stuck transaction or a stuck mint. The Compose stack in [`deploy/compose/compose.yml`](../deploy/compose/compose.yml) runs the same image on one machine; the repo holds no reverse proxy config.
## Tests and tools

| Command | What it does |
| --- | --- |
| `make tools` | Installs `sqlc`, `goose`, `oapi-codegen`, `templ` and `golangci-lint` into `./bin` |
| `make gen`, `make check-gen` | Run the code generators (`sqlc`, `oapi-codegen`, `templ`), or fail if they would change a file |
| `make lint` | Lints the code |
| `make test` | Unit tests. `RACE=1 make test` adds the race detector |
| `make test-contracts` | Builds the contracts image and runs `forge fmt --check` and `forge test` in it. Needs the network the first time (submodules, `solc`) |
| `make test-int` | Runs `make test-contracts`, then the integration tests, each with its own Postgres container |
| `make test-ui` | Runs the browser tests of the pages and the unit tests of the journey's helpers, against a stack that is already up (`make up`). Needs Node |
| `make test-e2e` | Starts its own stack (project `shop3-e2e`), runs the browser tests (B4), then the end-to-end tests (B1 to B3) and the P4 log scan, and stops the stack. Stop the `make up` stack first: the ports are the same |
| `make test-cross-app` | By hand only: the cross-app purchase journey against a running Drizzle stack and a shop on network-sim |
| `make smoke-testnet` | By hand only: deploys `ShopNFT` to Base Sepolia, runs the shop against Circle's testnet USDC and has the sample buyer buy one NFT. Needs funded wallets and keys in the environment ([how](../contracts/README.md#base-sepolia)) |
| `make image` | Builds the shop's image for the hosted deploy, tagged with the commit and `latest`. Pushes nothing |
| `make deploy-check` | Renders `deploy/k8s/shop3` with `kubectl kustomize`, then runs the Go test that checks its files. That test alone also runs in `make test` |

CI (ADR 0046) runs on pull requests into `dev` and `main`, and on manual dispatch. The fast jobs run everywhere: `make check-gen`, `make lint` and `make test` with the race detector. They need no Docker, so a pull request into `dev` gets its answer in minutes. The Docker jobs, `make test-int` and `make test-e2e`, run only on pull requests into `main` and on dispatch. Each change is still checked locally with all of these targets.

**Browser tests.** [`test/ui`](../test/ui/package.json) is a Node package with one dependency, `@playwright/test` 1.65.2, pinned exactly (ADR 0039). It tests what the handler tests cannot see: the content security policy as a browser enforces it, the layout, and the htmx swaps and polling. It is for tests only; the shop and its Dockerfile do not use it.

- `make up`, then `make test-ui`. `make test-e2e` runs the same suite first on its own stack, so the log scan also reads the browser's traffic.
- The tests use the `local` project, which expects the built-in mock acquirer. Each test makes the orders it needs through the API. They run against `SHOP3_UI_BASE_URL` (default `http://localhost:8082`; keep `localhost`, because the acquirer's CORS list names that origin).
- `PW_HEADED=1 make test-ui` opens the browser window.
- The browser is the Chromium that Playwright 1.65.2 expects. A run never downloads one, so if the build is missing, install it once by hand. CI installs the pinned Chromium (ADR 0042).
- `SHOP3_UI_ADMIN_KEY` overrides the stack's development admin key, which the order test uses to ship an order.

**The cross-app journey.** The `cross-app` project in `test/ui/tests/cross-app` is the one check that uses Drizzle as well: it signs up on the dashboard, issues a card, funds it and tops up treasury, pays for a tee from the Bag page with that card, then follows the purchase through the dashboard and a day close, and last waits (up to three minutes) for the order page to read "Paid out" with the payout's date and transfer hash. That needs Drizzle's network-sim with payouts on and the shop on `network-sim`. Drizzle's local Compose turns them on: `DRIZZLE_NETWORK_SIM_SETTLEMENT_KEY` (the Anvil development key; empty turns payouts off) and `DRIZZLE_NETWORK_SIM_MERCHANT_PAYOUTS` (`SHOP30000000001=` the shop's `SHOP3_WALLET_ADDRESS`), described under [Against network-sim](reference.md#against-network-sim). A second test checks that no request from the Bag page to the shop carried the card number, and that the card did reach the tokenizer, so the check could see it. It is acceptance scenario B5, and it skips itself unless `SHOP3_CROSS_APP=1`. Run it with `make test-cross-app`, with the shop started on `network-sim` (`SHOP3_ACQUIRER_URL` and `SHOP3_ACQUIRER_BROWSER_URL` set, the browser's origin in network-sim's CORS list). The journey's variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SHOP3_UI_BASE_URL` | `http://localhost:8082` | The shop the browser opens |
| `DRIZZLE_DASHBOARD_URL` | `http://localhost:8092` | Drizzle's dashboard |
| `NETWORK_SIM_URL` | `http://localhost:8091` | network-sim as the browser reaches it; clearing files are read here |
| `DRIZZLE_ACCOUNTS_URL` | `http://127.0.0.1:8090` | accounts-api, for the account ID |
| `DRIZZLE_CTL` | `drizzlectl` | The command that runs `drizzlectl`: a program and arguments split on spaces, run without a shell. Build it in Drizzle with `go build -o bin/drizzlectl.exe ./apps/drizzlectl/cmd/drizzlectl` |
| `SHOP3_UI_SECRET_FILE` | unset | A file the test writes the issued card number to, owner-only, for the log scan |

The card number never goes into a log line or an error message: failures are scrubbed of long digit runs. `make test-cross-app` creates the secret file, runs the journey, runs the Go log scan over the shop's Compose logs (`SHOP3_E2E_COMPOSE_PROJECT` names the project and defaults to `shop3`, the `make up` stack) and removes the file. Each run issues a new card and leaves a hold on network-sim and some rows on Drizzle, so use a stack you can throw away.

## How the three repos connect

Three repos make up one app ecosystem. Each one runs alone; connecting them is configuration.

```mermaid
flowchart LR
    Agent["AI agent (MCP client)"] --> Allowance["Allowance<br/>spending gateway"]
    Allowance -- "checkout sessions, x402" --> Shop3["Shop3<br/>storefront"]
    Allowance -- "sub-account API, card tokens" --> Drizzle["Drizzle and Pour<br/>card issuer processor"]
    Shop3 -- "acquirer API" --> Drizzle
```

Shop3's side of this picture: it charges cards through Drizzle's simulated network (`SHOP3_ACQUIRER=network-sim`, which calls Drizzle's acquirer API) or through its own mock. Allowance pays here with checkout sessions and x402. Shop3 never calls Allowance or Drizzle's sub-account API, and an MCP client can also shop here directly without Allowance.
