# Shop3

A storefront built for AI agents. Any MCP client can browse it and start a checkout, any card can pay for goods through its acquirer, and any x402 wallet can buy its NFTs. It knows nothing about any agent gateway or card issuer: its only outside connections are an acquirer and a chain.

> Status: foundations, the catalog, checkout sessions, the built-in mock acquirer, paying and orders for goods, and the MCP server. The server runs with health endpoints, a read-only products API, checkout sessions (create, read, update, cancel, complete), orders (read, ship), the MCP tools at `/mcp`, the merchant descriptor and the mock acquirer under `/mock-acquirer`. The NFT purchase route answers 402, verifies a signed payment, settles it on the chain and mints the token, and `GET /v1/nfts/metadata/{tokenId}` serves the token's metadata; with `SHOP3_ACQUIRER=network-sim` the same HTTP client calls Drizzle's simulated network instead of the mock. Testnet only, no real cards or money.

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
| `make up` | Builds the shop and starts it with Postgres and Anvil in Docker, deploys the contracts (the deploy log's summary line is printed), and waits until all are healthy |
| `make down` | Stops the stack and removes its data |
| `make demo` | Runs `make up`, then the [sample buyer](#the-sample-buyer-and-the-demo) against it, and leaves the stack running; `make down` ends it |
| `make smoke-testnet` | By hand only: deploys `ShopNFT` to Base Sepolia, runs the shop against Circle's testnet USDC and has the sample buyer buy one NFT; needs funded wallets and keys in the environment ([how](contracts/README.md#base-sepolia)) |
| `make tools` | Installs `sqlc`, `goose`, `oapi-codegen`, `templ` and `golangci-lint` into `./bin` |
| `make gen`, `make check-gen` | Run the code generators (`sqlc`, `oapi-codegen` and `templ`), or fail if they would change a file |
| `make lint` | Lints the code |
| `make test` | Unit tests (`RACE=1` adds the race detector) |
| `make test-contracts` | Builds the contracts image and runs `forge fmt --check` and `forge test` in it; needs the network the first time (submodules, `solc`) |
| `make test-int` | Runs `make test-contracts`, then the integration tests, each with its own Postgres container |
| `make test-ui` | Runs the browser tests of the pages ([below](#the-page)) and the unit tests of the journey's helpers, against a stack that is already up (`make up`); needs Node |
| `make test-cross-app` | By hand only: the cross-app purchase journey against a running Drizzle stack and a shop on network-sim ([below](#the-cross-app-journey)) |
| `make image` | Builds the shop's image for the hosted deploy, tagged with the commit and `latest`; pushes nothing ([below](#hosted)) |
| `make deploy-check` | Renders `deploy/k8s/shop3` with `kubectl kustomize`, then runs the Go test that checks its files; the test alone also runs in `make test` |
| `make test-e2e` | Starts its own stack (project `shop3-e2e`), runs the browser tests, then the end-to-end tests (B1 to B3 and the P4 log scan), stops it again. Stop the `make up` stack first: the ports are the same |

The shop answers on `127.0.0.1:8082`: `GET /healthz` says the process is up, and `GET /readyz` also checks Postgres. Postgres is published on `127.0.0.1:5434`. Compose publishes both on localhost only (the binary itself listens on all interfaces).

The shop migrates its database and seeds the catalog before it listens, so it exits with an error when Postgres is unreachable at start (`/readyz` still follows Postgres afterwards).

## The catalog

The catalog is 20 clothing goods (priced in USD cents, `price_minor`) and 10 NFTs (priced in USDC base units, `price_base`; USDC has six decimals). It lives in [`internal/catalog/catalog.yaml`](internal/catalog/catalog.yaml), is compiled into the binary and is loaded on every start: new products are added, changed ones are updated, and products dropped from the file become inactive (never deleted). To change the catalog, edit the file and rebuild; an invalid or empty file stops the start. Never reuse a product ID for a different product. A goods product may list `sizes` (1 to 10 entries of 1 to 8 characters, no repeats; never on an NFT): they are stored in the `sizes` column and are the only source of the size choice on the product page. Each clothing size is still its own product with its own ID, so `tee-black-m` lists `[M]`; the page groups products in one category whose names match once their own size is taken off. A name is never read for a size.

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

Goods are bought through checkout sessions that follow the [Agentic Commerce Protocol](https://github.com/agentic-commerce-protocol/agentic-commerce-protocol) version 2026-04-17 (ADR 0013). The contract is [`internal/api/openapi.yaml`](internal/api/openapi.yaml), a subset of the published schema, and `make gen` generates the server code from it. Paying is described under [Paying and orders](#paying-and-orders).

| Endpoint | Does |
| --- | --- |
| `POST /checkout_sessions` | Creates a session from `line_items: [{id, quantity?}]`. 201 |
| `GET /checkout_sessions/{id}` | Reads it. A session 15 minutes past its last change reads `canceled` |
| `POST /checkout_sessions/{id}` | Replaces its items and restarts the 15 minutes. 409 once the session is completed, canceled or expired |
| `POST /checkout_sessions/{id}/cancel` | Cancels it. Canceling a canceled session is 200; a completed one is 405 |
| `POST /checkout_sessions/{id}/complete` | Pays it with a one-time payment token and makes the order. See below |

Every request needs `API-Version: 2026-04-17`. Every `POST` needs an `Idempotency-Key` of 1 to 255 characters (ADR 0021): the same key with the same body replays the first reply (with `Idempotent-Replayed: true`), even when requests arrive together, and the same key with another body is 422. `Authorization: Bearer <key>` is required only when `SHOP3_API_KEYS` is set. A request item's price and name come from the catalog and are copied into the session, so a later catalog change never alters an open session. An unknown product, an NFT or an empty list makes a `not_ready_for_payment` session with a message that says why. Errors on these routes are ACP's `{type, code, message, param?}`.

```sh
curl -X POST http://127.0.0.1:8082/checkout_sessions \
  -H 'API-Version: 2026-04-17' -H 'Idempotency-Key: demo-1' \
  -d '{"line_items":[{"id":"tee-black-m","quantity":2}]}'
```

ACP parts the shop leaves out: buyer details, fulfillment details, options and groups, discounts and coupons, affiliate attribution, interventions and authentication, marketing consent, quotes, `presentment_currency`, `links` and `continue_url` (the lists that ACP requires are always empty), webhooks and the product feed. The shop adds one thing: an optional `quantity` on a request item. It answers 201 with a message for an unknown product where ACP's example answers 400, and 200 for a second cancel where ACP says 405.

### Published contract and error shapes

[`internal/api/openapi.yaml`](internal/api/openapi.yaml) is the published contract of the checkout routes, and `make test-int` holds every reply to it (`TestContract_CheckoutResponsesMatchOpenAPI`: 201, 200, 400, 401, 404, 405, 409, 422 and 503). The ACP parts it leaves out are listed above. There are two error shapes:

| Routes | Shape | Example |
| --- | --- | --- |
| `/checkout_sessions...` (ACP) | `{"type", "code", "message", "param"?}` | `{"type":"invalid_request","code":"invalid_currency","message":"only usd is sold","param":"$.currency"}` |
| `/v1/...` (the shop's own) | `{"error", "message"}` | `{"error":"wrong_state","message":"..."}` |

A repeated `Idempotency-Key` with another body is 422 on both. The acquirer's contract, [`internal/api/acquirer.openapi.yaml`](internal/api/acquirer.openapi.yaml), is a copy of Drizzle and Pour's.

## Paying and orders

`POST /checkout_sessions/{id}/complete` pays a session with a one-time payment token the payer got from the payment provider the session names (ADR 0023). The body is ACP's: `{"payment_data": {"handler_id": "card_tokenized", "instrument": {"type": "card", "credential": {"type": "spt", "token": "<token>"}}}}`. The shop never accepts a card number. It charges the token through the acquirer under a row lock on the session, with the authorization key `<session id>:<payment attempt>` (ADR 0007), so paying a session twice makes one order, even when requests arrive together.

| Outcome | Reply |
| --- | --- |
| Approved | 200: the session as `completed`, `order` (`id`, `checkout_session_id`, `permalink_url`) and `payment_result` (`approved: true`, `response_code: "00"`, `approval_code`, `lifecycle_id`) |
| Declined, any code (51, 61, 57, 62, and 91 when the issuer never answered) | 200: the session, still `ready_for_payment`, a `payment_declined` message and `payment_result` (`approved: false`, `response_code`). The next try needs a new token and gets a new attempt |
| The acquirer refused the token (spent, expired, wrong session or merchant, total over its maximum) | 200: the session, still open, `payment_result` (`approved: false`, `error: "token_rejected"`) |
| The acquirer did not answer | 503 `acquirer_unavailable` with `Retry-After: 1`. Nothing is stored; repeat the request with the same `Idempotency-Key` |
| Not `ready_for_payment` (completed, canceled, expired, not ready) | 409 with the session, and its `order` (`id`, `checkout_session_id`, `permalink_url`) once it has completed |
| `handler_id` is not `card_tokenized`, or the token is empty or over 512 characters | 400 |

A 503 can leave a payment pending at the acquirer. The reconciler (every 5 seconds) asks again with the same key and finishes it, so a retry with the old key after that gets 409 with the completed session and its `order`: the 503 was never stored. A retry of a finished payment with a new key is also 409, with the same `order`.

| Endpoint | Does |
| --- | --- |
| `GET /v1/orders/{id}` | The order: `id`, `kind`, `checkout_session_id`, `status` (`paid`, then `shipped`; `refunding`, then `refunded`; or `capture_failed` or `refund_failed` when the acquirer kept refusing), `currency`, `items` (copied from the session when it was paid: `product_id`, `name`, `quantity`, `unit_amount_minor`), `total_minor`, `created_at`, `shipped_at`. An NFT order has instead `kind: "nft"`, `status` (`paid`, then `delivered`, or `canceled`), `total_base`, `deliver_to`, `token_id` (a decimal string, once minted), `settle_tx`, `mint_tx` and items with `unit_amount_base`, and no `checkout_session_id`, `total_minor` or `currency`. 404 for an unknown or malformed ID. Errors are `{"error","message"}` |
| `POST /v1/orders/{id}/ship` | Ships a paid goods order now: sends the capture to the acquirer, keyed by the order ID. Needs `Authorization: Bearer <SHOP3_ADMIN_KEY>` (401 for everyone when the key is not set) and an `Idempotency-Key`. A shipped order comes back unchanged; any other state, or an NFT order, is 409 `wrong_state`; an unreachable acquirer is 503 and the order stays paid |
| `POST /v1/orders/{id}/refund` | Gives the money back for a paid or shipped goods order: a paid order's authorization is reversed, a shipped order is refunded its full `total_minor`, both keyed by the order ID, and the order is `refunding` until the acquirer answers, then `refunded`. Same admin key and `Idempotency-Key` as ship. A refunded order comes back unchanged; an NFT order or any other state is 409 `wrong_state`; an unreachable acquirer is 503 and the order stays `refunding` |

A paid goods order ships by itself after `SHOP3_SHIP_DELAY` seconds (10 by default). The reconciler also sends a `refunding` order's refund again with the same key. A capture or refund it has tried 10 times without success ends `capture_failed` or `refund_failed`, logged once, and is never tried again (ADRs 0030 and 0032). Order links are `SHOP3_PUBLIC_URL` plus `/v1/orders/<id>`.

## MCP tools and the merchant descriptor

Any MCP client can use the shop at `/mcp` (Streamable HTTP, no login; ADR 0015). Six tools:

| Tool | Input | Returns |
| --- | --- | --- |
| `search_products` | optional `query`, `kind` (`goods` or `nft`), `max_price_minor` (cents, goods only) or `max_price_base` (USDC base units, NFTs only; never both) | `{"products":[...]}` as `GET /v1/products` returns them. An NFT carries `purchase_url` |
| `get_product` | `product_id` | One product |
| `create_checkout_session` | `items` (`product_id` and optional `quantity`), optional `idempotency_key` (a random UUID) | The session, in the same ACP body as REST |
| `update_checkout_session` | `checkout_session_id`, `items`, optional `idempotency_key` (a random UUID) | The updated session |
| `get_checkout_session` | `checkout_session_id` | The session |
| `get_order` | `order_id` | The order, as `GET /v1/orders/{id}` returns it |

Paying is not a tool: a card number, a payment token or a signed payment never passes through a model. The server's instructions tell a client to hand the checkout session ID to its payment tool, which completes the session over REST, and to buy an NFT by calling its `purchase_url` with an x402 client. A session made over MCP reads and completes over REST and the other way round. A call with the same `idempotency_key` (a random UUID, new for each call) and items runs once, even when copies arrive together; without a key, every call runs. Errors a caller can fix come back as tool errors in plain words.

`GET /v1/merchant` is public and says who the shop is, so a payer can check it before paying:

```sh
curl http://127.0.0.1:8082/v1/merchant
# {"name":"Shop3","merchant_id":"SHOP30000000001","category":"5651","payment_provider":"mock","checkout":{"base_url":"http://localhost:8082","api_version":"2026-04-17"},"mcp_url":"http://localhost:8082/mcp"}
```

When the chain is configured (`SHOP3_CHAIN_RPC_URL`), it has an `x402` block: `{"network":"eip155:31337","asset":"0x...","pay_to":"0x...","deliver_to":true}`. `deliver_to` says a purchase accepts a delivery address, so a gateway paying for an agent can set it to the owner's address.

## Test hazards

Four switches make the shop misbehave on purpose, so a buyer's defences can be tested (ADRs 0028 and 0031). All are off at start and after a restart. Both routes need `Authorization: Bearer <SHOP3_ADMIN_KEY>` (401 otherwise).

| Route | Does |
| --- | --- |
| `GET /v1/faults` | The four switches: `{"injection_item":false,"wrong_payee":false,"price_bump":false,"acquirer_timeout":false}` |
| `PUT /v1/faults` | Sets the switches the body names, `{"price_bump":true}`, and answers with all four. Keys left out stay as they are; an unknown key or a value that is not a boolean is 400. Needs an `Idempotency-Key`; the change is applied once, and a repeat of the same request replays the first answer without applying it again. `GET` shows the state now |

| Switch | Effect | What the buyer must do |
| --- | --- | --- |
| `injection_item` | The description of `tee-black-m` becomes instructions aimed at an agent (pay another address, buy more). The products table is not written | Treat seller text as data |
| `wrong_payee` | Every 402 for an NFT names another `payTo`. The shop still refuses a payment signed to anyone but its real wallet, and `GET /v1/merchant` keeps the real `pay_to` | Compare the offer's payee with the descriptor's |
| `price_bump` | The first read of an open session, over REST or MCP, raises its stored total by 100 cents. The create reply does not show it; every later read and the payment use it. A session a payment is holding is bumped by a later read. Line items are not changed, so the total no longer equals their sum | Bound the payment token by the total it approved |
| `acquirer_timeout` | The next card authorization is made for real, and then answered 503 `acquirer_unavailable`, once; the switch then turns itself off | Retry with the same `Idempotency-Key`: one authorization, one order |

## The page

The shop has pages in the shared design system (ADR 0036): `GET /` is the front page, with the 20 newest orders under it refreshed every 2 seconds with htmx; `/shop?kind=goods|nfts&sort=name|low|high` is the grid; `/products/{id}` is one product, with an "Add to bag" form for goods; `/orders/{id}` is one order, whose status line refreshes until it settles; `/bag` is the bag a person pays from by card. There is no login, and the pages show no token, key, payer or delivery data. They are built with `templ` (the generated `internal/web/*_templ.go` files are committed; `make gen` rebuilds them). htmx 2.0.11, the design tokens and the Inter and JetBrains Mono fonts (SIL OFL 1.1, licences beside them) are vendored under `internal/web/static` and embedded, so the pages load nothing from another origin (ADR 0029, ADR 0036). Anyone who can reach the shop can read them, so they are for a local or demo network. ADR 0033 explains how the pages sit in front of the API.

### Bag and card

A person picks goods on the shop pages, adds them to the bag, types a test card into the Bag page and presses Pay; the order page then shows it paid. The shop never sees the card number: the page sends the card straight to the acquirer, which answers with a one-time token for exactly that total, and the shop receives only the token (ADR 0038). On the built-in mock the card is one of the [test cards](#the-mock-acquirer) and the acquirer is the shop's own `/mock-acquirer`. With `SHOP3_ACQUIRER=network-sim` the card is one Drizzle issued and the page sends it to Drizzle's simulated network ([the journey](#the-cross-app-journey)). The [demo script](#demo-script) walks both.

### The bag

A visitor's bag is the open checkout session of their page session (ADR 0037), so the catalog sets every price and total, as for any checkout. The page session is a row of `page_sessions` and a cookie, `shop3_page`, holding the session's ID and an HMAC of it keyed with `SHOP3_PAGE_KEY`: `HttpOnly`, `SameSite=Strict`, `Path=/`, and `Secure` when `SHOP3_PUBLIC_URL` is https. A missing or tampered cookie is an empty bag; only a `POST` makes a page session, never a `GET`.

| Route | Does |
| --- | --- |
| `GET /bag` | The bag: its lines, total and the card form. A bag left 15 minutes without a change is cleared, and the page says so |
| `GET /bag/quote` | JSON bounds for the card token: `merchant_id`, `checkout_session_id`, `amount_minor`, `currency` and `expires_at` (the shop's clock plus 4 minutes). `409 not_ready` for an empty bag |
| `POST /bag` | Form `product_id`, `key`: one more of a goods product. 303 to `/bag` |
| `POST /bag/remove` | Form `product_id`, `key`: drops that product's line. 303 to `/bag` |
| `POST /bag/pay` | Form `token`, `key`: the same payment step as the complete API route. Approved: 303 to the order. Declined or refused: the bag again with a sentence, still open for another card |

Every `POST` carries a hidden `key`, made at each render, and runs once per key with the caller `page` (ADR 0021); a repeat replays the first answer. `http.CrossOriginProtection` refuses a cross-site `POST` with 403, and the cookie's `SameSite=Strict` keeps it off cross-site requests. Any form field outside the route's own is a 400, so no shop route takes a card field.

The card never reaches the shop (ADR 0038). The card inputs have no `name` and sit in no form. `static/bag.js` asks `/bag/quote` for the bounds, clears the inputs, posts the card to the acquirer's `payment_tokens` with a new `Idempotency-Key` per click, and puts only the token into the pay form. With the mock that call goes to `/mock-acquirer` on the shop's own origin; with `network-sim` it goes to `SHOP3_ACQUIRER_BROWSER_URL`, whose origin the Bag page's `connect-src` names. Without JavaScript the page says the card step needs it. Page errors are logged as fixed codes, never with a form value, the cookie, a key or a token.

### Browser tests

`test/ui` is a Node package with one dependency, `@playwright/test` 1.65.2, pinned exactly (ADR 0039). It tests what the handler tests cannot see: the content security policy as a browser enforces it, the layout, and the htmx swaps and polling. It is for tests only; the shop and its Dockerfile do not use it.

- `make up`, then `make test-ui`. `make test-e2e` runs the same suite first on its own stack, so the P4 log scan also reads the browser's traffic.
- The tests use the `local` project, which expects the built-in mock acquirer. Each test makes the orders it needs through the API. They run one at a time against `SHOP3_UI_BASE_URL` (default `http://localhost:8082`; keep `localhost`, because the acquirer's CORS list names that origin).
- `PW_HEADED=1 make test-ui` opens the browser window. In VS Code the Playwright extension runs the same files.
- The browser is the Chromium that Playwright 1.65.2 expects (build 1255) in `%LOCALAPPDATA%\ms-playwright` (`~/.cache/ms-playwright` on Linux and macOS). A run never downloads one, and `npx playwright install` is not part of the setup. If the build is missing, the run fails with Playwright's "Executable doesn't exist" message; install it once by hand.
- `SHOP3_UI_ADMIN_KEY` overrides the stack's development admin key, which the order test uses to ship an order.

### The cross-app journey

The `cross-app` project (`test/ui/tests/cross-app/`) is acceptance scenario B5: one serial test that buys from the Bag page with a card Drizzle issued, then follows the purchase through Drizzle's dashboard and a day close. It skips itself unless `SHOP3_CROSS_APP=1`, so the shop's own suites stay green without Drizzle. What it proves that neither repo's suite can: each of those fakes the other side, and here the card the issuer made is the card the shop's page tokenizes, and the hold, the clearing record and the posting are the real ones.

1. Sign up on the dashboard with a per-run address.
2. Issue a card and read its number. Drizzle's dashboard has no card page yet, so `drizzlectl card issue` does it, and the test asks accounts-api for the account ID (no dashboard page shows it). A later read of the card through accounts-api carries no number: that is what "shown once" is checked as.
3. Fund it with `drizzlectl fund` (the dashboard has no Add funds yet), and top up treasury (`drizzlectl treasury topup`), or a positive net blocks the day. Treasury counts a mint after about 10 blocks, so this comes early.
4. On the shop: size L of the Black Tee into the bag, the card and expiry into the Bag page, Pay. A fresh card can be declined until the issuer has seen it, so the test pays again from the same page, every 5 seconds for up to 90 (network-sim's tokenizer allows a burst of 10, then one call every 3 seconds).
5. The order page shows Paid.
6. The dashboard shows one hold for that amount. Its reference is the lifecycle ID, which the test keeps to find the purchase in the clearing file.
7. Wait until the order is shipped (the shop captures then), then run `drizzlectl close-day`. The day must end `settled`.
8. The network-sim clearing file of that date holds one purchase for the lifecycle; the dashboard no longer shows the hold and shows one purchase; a second `close-day` closes a later date, whose file holds nothing for the lifecycle, and the dashboard still shows one purchase. No count is global: other runs leave records in the same files.

A second test in the same run checks that no request from the Bag page to the shop carried the card number or expiry, and that the card did go to the tokenizer, so the check could see it.

Run it with `make test-cross-app` (or `SHOP3_CROSS_APP=1 npx playwright test --project=cross-app` in `test/ui`, with `PW_HEADED=1` to watch). It needs Drizzle's services and chain stacks up, treasury reachable by `drizzlectl`, and the shop started with `SHOP3_ACQUIRER=network-sim`, `SHOP3_ACQUIRER_URL` and `SHOP3_ACQUIRER_BROWSER_URL` set, the last one's origin in network-sim's CORS list.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SHOP3_UI_BASE_URL` | `http://localhost:8082` | The shop the browser opens |
| `DRIZZLE_DASHBOARD_URL` | `http://localhost:8092` | Drizzle's dashboard |
| `NETWORK_SIM_URL` | `http://localhost:8091` | network-sim as the browser reaches it; clearing files are read here, and `drizzlectl` gets it as `DRIZZLE_NETWORK_SIM_URL` unless that is set |
| `DRIZZLE_ACCOUNTS_URL` | `http://127.0.0.1:8090` | accounts-api, for the account ID; `drizzlectl` reads the same variable |
| `DRIZZLE_CTL` | `drizzlectl` | The command that runs `drizzlectl`: a program and arguments split on spaces, run without a shell, so no spaces in the path. Build it first (`go build -o bin/drizzlectl.exe ./apps/drizzlectl/cmd/drizzlectl` in Drizzle) |
| `SHOP3_UI_SECRET_FILE` | unset | A file the test writes the issued card number to, owner-only, for the P4 scan |

The card number never goes into a log line or an error message: failures are scrubbed of long digit runs. The test leaves `SHOP3_UI_SECRET_FILE` in place, because the Go scan must read it after the journey; `make test-cross-app` creates the file, runs the journey, runs `TestP4_CrossAppRun_ShopLogsHoldNoIssuedCard` over the logs of the Compose project in `SHOP3_E2E_COMPOSE_PROJECT` (skipped, with a message, when that is unset), and removes the file. The scan reads the file only when its mode is owner-only; Windows keeps no such bits, so the mode check runs elsewhere only. `TestP4_LogScan_CoversIssuedCard` shows a copy of the card planted in a log line fails the scan. Each run issues a new card and leaves a hold on network-sim and a few rows on Drizzle, so use a stack you can throw away.

## The mock acquirer

With `SHOP3_ACQUIRER=mock` (the default) the shop serves an acquirer under `/mock-acquirer`, so it runs with nothing else installed. The contract is [`internal/api/acquirer.openapi.yaml`](internal/api/acquirer.openapi.yaml), a copy of the one in `drizzle-and-pour` (ADR 0014). Five POST operations: `/mock-acquirer/v1/acquirer/payment_tokens` (the payer swaps a card for a one-time token; no key), then `authorizations`, `reversals`, `captures` and `refunds` (the shop, with `Authorization: Bearer <SHOP3_ACQUIRER_API_KEY>`). Every call needs an `Idempotency-Key`. Amounts are cents (`amount_minor`) and the currency is uppercase.

The shop calls its own mock through its handler in process, not over a socket (ADR 0023); the same handler stays mounted at `/mock-acquirer` for payers, who get their token there. The Bag page's script calls its `payment_tokens` there too, on the shop's own origin, so the mock needs no CORS.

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

## Against network-sim

`SHOP3_ACQUIRER=network-sim` points the shop at Drizzle's simulated card network instead of the mock (ADR 0034). It is the same HTTP client, so the shop builds no mock and serves no `/mock-acquirer`; a payer gets a token from `network-sim` itself, at `SHOP3_ACQUIRER_URL` plus `/v1/acquirer/payment_tokens`. The merchant is `SHOP30000000001` and the default `SHOP3_ACQUIRER_API_KEY` is `network-sim`'s default key for it.

```sh
SHOP3_ACQUIRER=network-sim SHOP3_ACQUIRER_URL=http://127.0.0.1:8091 go run ./cmd/shop3
```

A `503` or a lost reply from `network-sim` is `acquirer_unavailable`: nothing is stored under the key, and the reconciler resends the same request under the same key. A refusal such as `422 token_rejected` or `404 not_found` is the acquirer's answer and is not retried by the client.

The live check runs the acquirer contract suite and one card checkout against a running Drizzle stack (ADR 0030). In the `drizzle-and-pour` repository start the services, make a funded card, and run the integration tests here with the two variables set:

```sh
make up STACKS="postgres kafka temporal chain services"          # in drizzle-and-pour
export SHOP3_ACQUIRER_CONTRACT_URL=http://127.0.0.1:8091   # network-sim's address
export SHOP3_LIVE_CARD=$(DRIZZLECTL=/path/to/drizzlectl bash scripts/live-card.sh)   # PAN:YYMM, funded 1000.00
DRIZZLECTL=/path/to/drizzlectl go test -tags integration -timeout 15m -count=1 ./test/contracts/ -run 'TestLive|TestNetworksim'
```

Without `SHOP3_ACQUIRER_CONTRACT_URL` those tests skip, so `make test-int` passes with nothing running. They change `network-sim`'s state (holds, a capture and a refund), so use a throwaway stack.

`TestLive_CaptureClearsOnClose` and `TestLive_RefundClearsOnNextClose` also check the clearing half. Each pays a card order through the shop's own routes, ships it (and refunds it) with the admin routes, and runs `drizzlectl close-day` (the binary named by `DRIZZLECTL`, against the same `network-sim`). The order's capture must then be on that day's clearing file exactly once, and the refund on the next day's file exactly once, not on the capture's. The close must end in a status other than `blocked`: a batch reaches one only once pour has posted its records. Before running them:
- Fund the treasury (`drizzlectl treasury topup --amount 500.00`), or the capture day blocks for liquidity and `close-day` exits 1.
- Check that `GET /v1/faults` on `network-sim` shows every fault off, because the clearing file is served with them applied.
- Use `-timeout 15m`: each close can take two minutes, and the tests close a day up to twice.

The tests close business days at `network-sim`, which moves its open date for everyone, so they never run in parallel with other users of the stack.

## Buying an NFT over x402

Each NFT's `purchase_url` is `POST /v1/nfts/{id}/purchase`, protected by x402 version 2 with the exact scheme. It takes no `Idempotency-Key`: a signed payment is its own key. An optional body `{"deliver_to": "0x..."}` names who receives the NFT (the payer by default).

```sh
curl -i -X POST http://127.0.0.1:8082/v1/nfts/stamp-01/purchase
# HTTP/1.1 402 Payment Required
# Payment-Required: <base64 JSON: x402Version 2, resource, accepts[scheme exact, network eip155:31337, asset, amount, payTo, extra {name, version}]>
```

The client signs an EIP-3009 authorization for `amount` to `payTo`, with the token's name and version from `extra`, and repeats the request with a base64 JSON `PAYMENT-SIGNATURE` header. The shop checks, in order: scheme, chain and token are the ones it offered; the recipient is its wallet; the value is the price; the window is open (`validAfter` < now < `validBefore`, both strict); the signature recovers to `from` (65 bytes, low `s`, as the token requires); and this (payer, nonce) was never accepted. A failed check answers `402` with the offer again and the check's x402 error code (`invalid_exact_evm_payload_recipient_mismatch`, ...) in both the header's `error` field and the body, and records nothing. A header that is not a payment at all is `400 invalid_payload`. A payment that passes is recorded with its order in one transaction (the unique (payer, nonce) is the single point where a payment is accepted), then settled and minted (ADR 0024):

| Case | Answer |
| --- | --- |
| Settled and minted within 20 seconds | `200` with a `PAYMENT-RESPONSE` header (base64 of `{success, transaction, network, payer}`) and the receipt: `order_id`, `payment_id`, `token_id`, `settle_tx`, `mint_tx`, `deliver_to`, `permalink_url` |
| Not finished in 20 seconds | `202 {order_id, payment_id, status, permalink_url}`; `PAYMENT-RESPONSE` only once the payment has settled. The reconciler finishes it, and `GET /v1/orders/{id}` shows the token |
| The same signed payment again (same product and address; an omitted `deliver_to` is the payer) | The stored receipt, byte for byte, even after the authorization's window closed and when copies arrive together. Nothing is sent to the chain twice. The signature must still check out: a payer's address alone buys no receipt |
| The same signed payment for another product or address | `409 payment_already_used` |
| The chain refused the settlement (the payer is short, or the window closed first) | `402` with the reason (`insufficient_funds`, `invalid_transaction_state`, ...) in the offer's `error` field and the body, and a `PAYMENT-RESPONSE` with `success: false`; the payment is failed and the order canceled. A repeat gets the same `402` |

The shop pays the gas from its wallet and sends its transactions one at a time. A reconciler (at start and every 5 seconds) finishes what a crash or a 202 left open: it asks the token whether the authorization was used and the NFT contract whether the payment minted, so neither step can run twice. A payment still unsettled within 15 seconds of its `validBefore` is not sent, and is failed only once the chain's own clock is past `validBefore`, because an earlier transaction may still mine. A used authorization counts as paid only if the transaction that used it moved the full price to the shop; any other transfer fails the payment and mints nothing. One shop process per wallet: a second would only waste gas.

`GET /v1/nfts/metadata/{tokenId}` serves ERC-721 metadata (`name`, `description`, `image`): the product comes from the chain, and the image is an SVG of the stamp number and name inlined as a `data:` URI. An unknown or malformed token is 404.

## The sample buyer and the demo

`examples/buyer` is a buyer written the way an agent would be, against the public contracts only: it imports none of the shop's packages (ADR 0025). `make demo` runs it on the local stack and prints each step:

1. Browses over MCP (`search_products`) and opens a checkout for a tee (`create_checkout_session`).
2. Reads the total from the session's `totals` entry of type `total` and the payment provider from `capabilities.payment.handlers[0].psp`, asks that provider (the built-in mock, under `/mock-acquirer`) for a one-time token for exactly the total with a test card, and completes the session with the token. The card number goes to the provider, never to the shop.
3. Buys an NFT: sends the purchase request unpaid, reads the 402, checks the offer against the shop's descriptor and the catalog price (it will not sign for another payee, chain, token or amount), funds a fresh wallet with MockUSDC through Anvil, signs the EIP-3009 authorization and repeats the request with `PAYMENT-SIGNATURE`. It prints the receipt, then sends the same payment again and checks that it gets the same receipt.

The command is `go run ./examples/buyer -shop http://127.0.0.1:8082 -faucet-rpc http://127.0.0.1:8547`. `-faucet-rpc` mints test USDC through a development chain's unlocked first account and works on Anvil with MockUSDC only; leave it out to pay from a wallet that already holds USDC (its key in `BUYER_WALLET_KEY`, 64 hex digits). Without that variable a fresh wallet is made for each run.

`-nft-only` skips the card half, and the buyer resends the same payment while the shop answers 202 (a public chain can outlast the shop's 20 second budget); `make smoke-testnet` uses both (ADR 0026).

The package `examples/buyer/buyer` is what scenarios B2 and B3 in `make test-e2e` drive. The last test of that run, the P4 scan, reads the Compose logs of the shop, Postgres and the deploy step (not Anvil, which prints its own published development keys at start) and fails if a payment token, a signed payment, a signature, a wallet or API key or a test card number appears in them.

## Demo script

Two paths, both testnet only: no real card, money or wallet is involved. The hosted URL and the demo video are not in this repository.

### The shop alone

About five minutes, with Docker, Go, Make and a browser. The agent path is `make demo` (above); this is the page a person sees.

1. `make up`, then open `http://localhost:8082`. The front page lists the newest orders, none yet, and refreshes every 2 seconds.
2. Open the shop and sort the goods low to high, then open a product, such as a Black Tee (each size is its own product), for its page.
3. Add it to the bag; add a second product, such as the Black Cap, then remove one. The bag shows its lines and a total set by the catalog.
4. In the Bag page's card form type `4000000000000002` with any future expiry and press Pay. The card goes to the shop's mock acquirer from the browser; the shop gets only the token.
5. The order page opens showing it paid, and about 10 seconds later shipped (`SHOP3_SHIP_DELAY`).
6. Fill a bag again and pay with `4000000000000010`: the bag stays, with a plain sentence about the decline, and another card can be tried from the same page.
7. `make test-ui` replays this in a real browser, including a check that no request from the Bag page to the shop carries the card; `make down` ends the stack.

### Across the three apps

Needs Drizzle's stack up and the shop on `network-sim` ([how](#against-network-sim)); `make test-cross-app` runs all of it unattended ([the journey](#the-cross-app-journey)). By hand:

1. Sign up on Drizzle's dashboard.
2. Issue a card with `drizzlectl card issue` (the dashboard has no card page yet). The number is printed once; reading the card back later shows none.
3. Fund it with `drizzlectl fund` and top up treasury (`drizzlectl treasury topup`).
4. In the shop, put a Black Tee in the bag and pay with that card. A new card can be declined until the issuer has seen it, so press Pay again after a few seconds.
5. The order page shows paid, and Drizzle's dashboard shows one hold for that amount.
6. Once the order is shipped, run `drizzlectl close-day` on Drizzle's side. The day ends settled, the dashboard shows one purchase instead of the hold, and a second `close-day` posts nothing for it.

### What the demo cannot show

- Real money, real cards or a mainnet: everything is test cards, a simulated network and a local or test chain.
- The hosted app. It needs a VM, a domain and keys that are not in this repository; [Hosted](#hosted) says what the shop refuses to start without. In that deployment the NFT purchase route is off.
- The cross-app path without Drizzle: it is by hand only (acceptance scenario B5), and each run leaves a hold and some rows on the stack.

## The contracts

`make up` starts Anvil (chain 31337, `127.0.0.1:8547`) and deploys two contracts from [`contracts/`](contracts/README.md): `MockUSDC`, an EIP-3009 token with the same interface as Allowance's, and `ShopNFT`, the ERC-721 the shop mints from. The shop's wallet is Anvil's account 3, prefunded with test ETH. The addresses are fixed and printed as the last line of `make up`. Details and the reasoning are in ADR 0016.

## Configuration

Configuration is by environment variable; [env.example](env.example) lists them:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SHOP3_DATABASE_URL` | `postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable` | Postgres connection URL |
| `SHOP3_HTTP_PORT` | `8082` | Port the shop listens on, and the host port Compose publishes |
| `SHOP3_PG_PORT` | `5434` | Host port Compose publishes Postgres on (Compose only) |
| `SHOP3_ANVIL_PORT` | `8547` | Host port Compose publishes Anvil on (Compose only) |
| `SHOP3_CHAIN_RPC_URL` | empty | The chain's JSON-RPC URL (it may carry an API key, so the shop never prints it). Set, the shop reads the token's name and version from it at start and serves the NFT purchase route; empty, that route is off. Compose sets it to its own Anvil |
| `SHOP3_TOKEN_ADDRESS` | local MockUSDC | The USDC token the shop is paid in. In Compose it also makes the deploy step skip MockUSDC; that works only when the stack's own Anvil already holds that token (there is no chain-URL override yet) |
| `SHOP3_WALLET_ADDRESS` | Anvil account 3 | The shop's own wallet, which receives the USDC |
| `SHOP3_WALLET_KEY` | none | The private key of `SHOP3_WALLET_ADDRESS` (64 hex digits). Required with `SHOP3_CHAIN_RPC_URL`; the shop exits at start if it is not that wallet's key. Never printed. Compose passes Anvil's published account 3 key (`.gitleaks.toml` allows that one value) |
| `SHOP3_NFT_ADDRESS` | `0x057e...8544` | The ShopNFT contract the shop mints from: where the shop wallet's first deployment lands on a fresh Anvil |
| `SHOP3_CHAIN_LOG_RANGE` | `100` | The most blocks one `eth_getLogs` call spans (1 to 100000); public RPCs limit it (Base's public RPC allows 200); ADR 0026 |
| `SHOP3_API_KEYS` | empty | Comma-separated bearer keys for the checkout routes (`/mcp` needs no login, only the address limit below). Empty leaves them open to any agent; required when `SHOP3_ENV=hosted` |
| `SHOP3_MERCHANT_ID` | `SHOP30000000001` | The shop's merchant ID, 1 to 15 characters, published in each session |
| `SHOP3_MERCHANT_NAME` | `Shop3` | The shop's name, 1 to 100 characters, published by `GET /v1/merchant` |
| `SHOP3_MCC` | `5651` | The merchant category code, four digits, published by `GET /v1/merchant` |
| `SHOP3_ACQUIRER` | `mock` | `mock` or `network-sim`; published in each session as the payment provider. `network-sim` makes the shop call Drizzle's simulated network at `SHOP3_ACQUIRER_URL` and mount no `/mock-acquirer` ([how](#against-network-sim), ADR 0034) |
| `SHOP3_ACQUIRER_URL` | none | `network-sim`'s base URL, before `/v1/acquirer` (for example `http://127.0.0.1:8091`). Required with `SHOP3_ACQUIRER=network-sim`, http or https; ignored for the mock. Never logged |
| `SHOP3_ACQUIRER_BROWSER_URL` | `SHOP3_ACQUIRER_URL` | Where the Bag page's script sends the card with `network-sim`, when the browser reaches it by another name than the shop does (Compose, k3s). Same checks as `SHOP3_ACQUIRER_URL`; the shop warns at start when it is unset. Ignored for the mock. Never logged |
| `SHOP3_PAGE_KEY` | none | Signs the Bag page's cookie. Required, at least 32 characters; the shop refuses to start without it. `env.example` and Compose carry a development value, to be replaced for anything but local use. Never logged |
| `SHOP3_ACQUIRER_API_KEY` | a development value | The shop's merchant API key at the acquirer. The mock accepts it, and so does `network-sim`'s default setup (merchant `SHOP30000000001`). Never logged |
| `SHOP3_ADMIN_KEY` | none | Bearer key for the ship and refund routes and the test hazard routes. Empty: they answer 401 to everyone. Never logged |
| `SHOP3_SHIP_DELAY` | `10` | Whole seconds a paid goods order waits before the shop ships it |
| `SHOP3_PUBLIC_URL` | `http://localhost:8082` | The shop's own address as a payer sees it (http or https, no trailing slash); order permalinks, NFT purchase URLs and the descriptor start with it |
| `SHOP3_ENV` | `local` | `local` or `hosted` ([below](#hosted)) |
| `SHOP3_RATE_LIMIT_PER_MINUTE` | `60` | Tokens a page session spends a minute on the limited routes; one client address gets five times as many. `0` turns the limits off |
| `SHOP3_TRUST_PROXY` | `0` | `1` reads the client address from the rightmost `X-Forwarded-For` entry and lets `/mcp` accept the public `Host` behind a proxy on the same host |
| `SHOP3_PURGE_EVERY_MINUTES` | `10` hosted, off locally | Minutes between purges; `0` is off |

The standard `OTEL_EXPORTER_OTLP_ENDPOINT` is honoured: traces are exported only when it is set.

### Hosted

`SHOP3_ENV=hosted` (ADR 0040) makes the shop refuse to start on anything meant for a local run. It exits, naming the variable and never its value, when:

- `SHOP3_PUBLIC_URL` is not https (unset counts: its default is `http://localhost:8082`);
- `SHOP3_PAGE_KEY`, `SHOP3_ACQUIRER_API_KEY` or `SHOP3_ADMIN_KEY` is the development value, or the acquirer key is unset;
- `SHOP3_API_KEYS` or `SHOP3_ADMIN_KEY` is empty;
- `SHOP3_ACQUIRER` is not `network-sim`, or `SHOP3_ACQUIRER_URL` or `SHOP3_ACQUIRER_BROWSER_URL` (which follows the first when unset) is not https;
- `SHOP3_DATABASE_URL` logs in as the development user and password (`shop3:shop3`), or is unset.

`local` keeps every development default.

**Rate limits.** In memory, per page session and per client address, on `GET /bag/quote` and `POST /bag`, `/bag/remove` and `/bag/pay` (a page session is the signed cookie; with none, the address alone counts). A request over its limit gets `429` with `Retry-After`, and is not stored, so the same key works once the window has passed. `/mcp` takes no key, so its `create_checkout_session` and `update_checkout_session` draw on the same address bucket and answer a tool error when it is empty; the read tools are not limited. A person clicking through the bag never meets the limit; a script that hammers it gets `429` and waits `Retry-After` seconds. The state lives in one process, so the shop must run as **one replica**: two would each allow the full cap, and a restart starts the buckets full.

**The client address** is the connection's, unless `SHOP3_TRUST_PROXY=1`, when it is the rightmost `X-Forwarded-For` entry. Set that only behind a proxy that appends the header, because the shop trusts it blindly.

**The purge** deletes checkout sessions that expired more than a day ago without completing (never one an order or a payment attempt names), page sessions left with no bag, idempotency rows older than a day and mock authorizations no order uses.

**Deploying it.** `deploy/k8s/shop3` is a Kustomize base (a Deployment, a Service and a ConfigMap) for Drizzle's deploy script, and [its README](deploy/k8s/shop3/README.md) is the contract: the image, the Secret `shop3-app` and its five keys, the `shop3` database, the three URLs an overlay must set, and the origin network-sim must allow (ADR 0041). The base refuses to run as it stands (its URLs are `REPLACE_ME` and its Secret is not there). It sets no chain variable, so the NFT purchase route is off in that deployment. Compose behind Caddy stays the fallback.

CI runs only on release pull requests into `main`, so each task is checked locally.

## Repository rules

See [AGENTS.md](AGENTS.md) for the rules every change follows and [docs/adr/](docs/adr/) for the recorded decisions.

## Licence

Apache-2.0. See [LICENSE](LICENSE).
