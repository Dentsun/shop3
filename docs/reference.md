# Reference

The details behind the [README](../README.md): how a checkout runs step by step, the catalog, the checkout and order API, the MCP tools, the pages and the bag, the acquirers, NFTs over x402 and the configuration. Setup, tests and operations are in [development.md](development.md).

## How a checkout runs

### A card checkout

The sequence is the diagram in the README. The rules behind it:

- A session copies each product's name and price from the catalog when it is written. A later catalog change never alters an open session or a past order (P5).
- A session with goods stays `not_ready_for_payment` until it has a fulfillment address (ADR 0050). The order copies the buyer and the address, and the order page shows "Ship to".
- The acquirer issues the payment token to the payer, for one session and one merchant, up to a maximum amount, for a short time. The shop's own API never accepts a card number.
- Completing a session takes the session's row lock, writes the payment intent first, then authorizes under the key `<session ID>:<attempt>` (ADR 0007). A decline raises the attempt, so the next token gets a new key. An acquirer that does not answer gets a 503 and nothing is stored; the same `Idempotency-Key` retries it.
- A reconciler runs every 5 seconds. It finishes card payments left pending and ships paid orders once their delay has passed. Shipping captures the authorization, keyed by the order ID. It also asks the acquirer for its payouts while a shipped order waits, and marks an order `settled` once a confirmed payout lists its capture (ADR 0051).

### An NFT purchase over x402

The sequence is the diagram in the README. The rules behind it:

- The 402 offer names the scheme (`exact`), the chain, the USDC contract, the price in base units, the shop wallet as `payTo`, and the token's own EIP-712 name and version.
- The shop checks the payment in a fixed order: the header's shape and version, scheme, network, asset, recipient, value, validity window and signature. A failed check records nothing. The last step is the insert that makes (payer, nonce) unique, so a signed payment is accepted once.
- If settling and minting are not done within 20 seconds, the reply is 202 and the reconciler finishes the sale. A repeat of the same payment returns the stored receipt byte for byte, and nothing is sent to the chain twice.
- The shop pays gas from its own wallet and sends its transactions one at a time.
- A gas price above `SHOP3_MAX_GAS_GWEI`, or a shop transaction still in flight, sends nothing: the purchase waits (202) and the reconciler sends once the chain clears. The first cap hit of a spike is logged at warn level with the price and the cap; a spike that outlasts the payment's validity window still ends it as expired. A transaction that never mines pauses NFT sales until a person replaces it at the same nonce; the shop logs it at error level after 10 minutes (ADR 0047).

### Checkout session states

```mermaid
stateDiagram-v2
    [*] --> not_ready_for_payment: create
    not_ready_for_payment --> ready_for_payment: update leaves goods, all sellable, and an address
    ready_for_payment --> not_ready_for_payment: update leaves an item not sellable, or no goods
    ready_for_payment --> completed: approved
    ready_for_payment --> canceled: cancel, or 15 minutes after the last change
    not_ready_for_payment --> canceled: cancel, or 15 minutes after the last change
```

A new session is never ready: a session of goods needs an address first, and one without goods (empty, NFTs, unknown products) can never be paid. An address is kept through later item changes. A session that is open and 15 minutes past its last change reads `canceled`. The row is not rewritten: the read decides it.

## Catalog

The catalog is 33 goods (tees, long sleeves, crewnecks, hoodies, jackets, caps, bucket hats and beanies), priced in USD cents (`price_minor`), and 32 pixel-art cat NFTs, `cat-01` to `cat-32`, priced in USDC base units (`price_base`; USDC has six decimals). Every product has a picture, `image` (`/static/products/<id>.png`), served by the pages under `img-src 'self'`; the pictures were cut from one product sheet by [`scripts/cropsheet`](../scripts/cropsheet/main.go), which re-cuts a sharper sheet of the same layout without code changes (ADR 0049). It lives in [`internal/catalog/catalog.yaml`](../internal/catalog/catalog.yaml), is compiled into the binary and is loaded on every start. New products are added, changed ones are updated, and products dropped from the file become inactive, never deleted. Never reuse a product ID for a different product. An invalid or empty file stops the start.

A goods product may list `sizes` (1 to 10 entries of 1 to 8 characters, no repeats; never on an NFT). The Black Tee is sold per size, as `tee-black-m` (`M`) and `tee-black-l` (`L`), and the product page groups products whose names match once their size is taken off. Other clothing is one product listing `S`, `M`, `L` and `XL`: a line item holds only a product and a quantity, so the size a buyer wants is not recorded yet (ADR 0049). A name is never read for a size.

| Endpoint | Returns |
| --- | --- |
| `GET /v1/products` | `{"products":[...]}`, goods first, then NFTs, each by name. Never paginated |
| `GET /v1/products/{id}` | One product, or 404 |

`GET /v1/products` takes these optional parameters:

| Parameter | Meaning |
| --- | --- |
| `q` | Search text, at most 100 characters. Every word must appear (any case) in the name, description or category |
| `kind` | `goods` or `nft` |
| `max_price_minor` | Goods priced at or under this many cents. NFTs never match |
| `max_price_base` | NFTs priced at or under this many USDC base units. Goods never match |

The two price filters cannot be combined, and each conflicts with the other kind. Contradictory or malformed parameters are 400 with `{"error":"invalid_request","message":"..."}`.

```sh
curl 'http://127.0.0.1:8082/v1/products?q=tee&max_price_minor=3500'
# {"products":[{"id":"tee-black-l","kind":"goods","name":"Black Tee (L)","description":"Plain black cotton tee, large.","category":"tees","price_minor":3500,"currency":"usd"}, ...]}
```
## Checkout sessions

Goods are bought through checkout sessions shaped after the [Agentic Commerce Protocol](https://github.com/agentic-commerce-protocol/agentic-commerce-protocol), version 2026-04-17 (ADR 0013). The contract is [`internal/api/openapi.yaml`](../internal/api/openapi.yaml), a subset of the published schema; `make gen` generates the server code from it.

| Endpoint | Does |
| --- | --- |
| `POST /checkout_sessions` | Creates a session from `line_items: [{id, quantity?}]`. 201 |
| `GET /checkout_sessions/{id}` | Reads it |
| `POST /checkout_sessions/{id}` | Replaces its items (`line_items`), or stores the buyer (`buyer`) and the address (`fulfillment_details.address`) without re-pricing, or both, and restarts the 15 minutes. 409 once it is completed, canceled or expired |
| `POST /checkout_sessions/{id}/cancel` | Cancels it. Canceling a canceled session is 200; a completed one is 405 |
| `POST /checkout_sessions/{id}/complete` | Pays it with a one-time payment token and makes the order. See [paying and orders](#paying-and-orders) |

Every request needs `API-Version: 2026-04-17`. Every `POST` needs an `Idempotency-Key` of 1 to 255 characters (ADR 0021): the same key with the same body replays the first reply, marked `Idempotent-Replayed: true`, even when copies arrive together; the same key with another body is 422. `Authorization: Bearer <key>` is required only when `SHOP3_API_KEYS` is set. An unknown product, an NFT or an empty list makes a `not_ready_for_payment` session (still 201) with a message that says why, and so does a session of goods without an address (a `missing` message at `$.fulfillment_details.address`).

```sh
curl -X POST http://127.0.0.1:8082/checkout_sessions/cs_...   -H 'API-Version: 2026-04-17' -H 'Idempotency-Key: demo-2'   -d '{"buyer":{"full_name":"Ada Lovelace","email":"ada@example.com","phone_number":"+15551234567"},
       "fulfillment_details":{"address":{"name":"Ada Lovelace","line_one":"1 Main St","city":"Springfield","state":"IL","postal_code":"62701","country":"US"}}}'
```

The buyer keeps `full_name`, `email` (required in a buyer) and `phone_number`; REST ignores other buyer and fulfillment fields, and the MCP tool's schema lists only these. The address needs `name`, `line_one`, `city`, `state`, `postal_code` and a two-letter `country`; `line_two` is optional. Fields are trimmed, hold no control character, and are at most 100 characters (postal code 20, phone 32, email 254). A bad field is 400 `invalid_request` with its `param`. The session never repeats the buyer or the address back, so a model reading it over MCP does not see them.

```sh
curl -X POST http://127.0.0.1:8082/checkout_sessions \
  -H 'API-Version: 2026-04-17' -H 'Idempotency-Key: demo-1' \
  -d '{"line_items":[{"id":"tee-black-m","quantity":2}]}'
```

ACP parts the shop leaves out: the buyer's other fields, fulfillment options and groups, discounts, affiliate attribution, interventions and authentication, marketing consent, quotes, `presentment_currency`, `continue_url`, webhooks and the product feed. `links` is always present and empty, as ACP requires; `continue_url` is left out. The shop adds one thing: an optional `quantity` on a request item. It answers 201 with a message for an unknown product where ACP's example answers 400, and 200 for a second cancel where ACP says 405.

Two error shapes:

| Routes | Shape | Example |
| --- | --- | --- |
| `/checkout_sessions...` (ACP) | `{"type", "code", "message", "param"?}` | `{"type":"invalid_request","code":"invalid_currency","message":"only usd is sold","param":"$.currency"}` |
| `/v1/...` (the shop's own) | `{"error", "message"}` | `{"error":"wrong_state","message":"..."}` |

[`internal/api/openapi.yaml`](../internal/api/openapi.yaml) is the published contract of the checkout routes. `make test-int` holds every reply to it (`TestContract_CheckoutResponsesMatchOpenAPI`, which covers 201, 200, 400, 401, 404, 405, 409, 422 and 503).
## Paying and orders

`POST /checkout_sessions/{id}/complete` pays a session with a one-time payment token from the payment provider the session names (ADR 0023). The body is ACP's: `{"payment_data": {"handler_id": "card_tokenized", "instrument": {"type": "card", "credential": {"type": "spt", "token": "<token>"}}}}`. The shop checks that `handler_id` is `card_tokenized`, the handler the session publishes, and that the token is non-empty and at most 512 characters. `credential.type` must be present, but the shop does not check its value. The shop charges the token through the acquirer under the session's row lock, so paying a session twice makes one order, even when requests arrive together (acceptance P1).

| Outcome | Reply |
| --- | --- |
| Approved | 200: the session as `completed`, its `order` (`id`, `checkout_session_id`, `permalink_url`) and `payment_result` (`approved: true`, `response_code: "00"`, `approval_code`, `lifecycle_id`) |
| Declined (51, 61, 57, 62, and 91 when the issuer never answered) | 200: the session, still `ready_for_payment`, a `payment_declined` message and `payment_result` (`approved: false`, `response_code`). The next try needs a new token and gets a new attempt |
| The acquirer refused the token (spent, expired, wrong session or merchant, total over its maximum) | 200: the session, still open, with `payment_result` (`approved: false`, `error: "token_rejected"`) |
| The acquirer did not answer | 503 `acquirer_unavailable` with `Retry-After: 1`. Nothing is stored; repeat the request with the same `Idempotency-Key` |
| The shop is busy: no payment slot within 5 seconds, or no database connection for the payment intent within 10 | 503 `busy` with `Retry-After: 1`. Nothing is stored; repeat with the same `Idempotency-Key` (ADR 0048). The Bag page shows the bag again with a 503 |
| Not `ready_for_payment` (completed, canceled, expired, not ready) | 409 with the session, and its `order` once it has completed |
| `handler_id` is not `card_tokenized`, or the token is empty or over 512 characters | 400 |

A 503 can leave a payment pending at the acquirer. The reconciler asks again under the same key and finishes it, so a later retry with the old key gets 409 with the completed session and its order. A retry of a finished payment with a new key is also 409, with the same order.

| Endpoint | Does |
| --- | --- |
| `GET /v1/orders/{id}` | A goods order: `id`, `kind`, `checkout_session_id`, `status` (`paid`, then `shipped`, then `settled` once the acquirer has paid it out (ADR 0051); `refunding`, then `refunded`; or `capture_failed` or `refund_failed` when the acquirer kept refusing), `currency`, `items` (`product_id`, `name`, `quantity`, `unit_amount_minor`), `total_minor`, `created_at`, `shipped_at`. An NFT order has `kind: "nft"`, `status` (`paid`, then `delivered`, or `canceled`), `total_base`, `deliver_to`, `token_id` (a decimal string once minted), `settle_tx`, `mint_tx` and items with `unit_amount_base`. 404 for an unknown or malformed ID |
| `POST /v1/orders/{id}/ship` | Ships a paid goods order now: sends the capture to the acquirer, keyed by the order ID. Needs `Authorization: Bearer <SHOP3_ADMIN_KEY>` and an `Idempotency-Key`. A shipped or settled order comes back unchanged; any other state, or an NFT order, is 409 `wrong_state`; an unreachable acquirer is 503 and the order stays paid |
| `POST /v1/orders/{id}/refund` | Gives the money back for a paid, shipped or settled goods order. A paid order's authorization is reversed; a shipped or settled order is refunded its full `total_minor`. Both are keyed by the order ID, and the order is `refunding` until the acquirer answers, then `refunded`. Same admin key and `Idempotency-Key`. A refunded order comes back unchanged; an NFT order or any other state is 409 `wrong_state`; an unreachable acquirer is 503 and the order stays `refunding` |

A paid goods order ships by itself after `SHOP3_SHIP_DELAY` seconds (10 by default). The reconciler also sends a `refunding` order's refund again under the same key. A capture or refund that fails 10 times ends `capture_failed` or `refund_failed`, is logged once and is never tried again (ADRs 0030 and 0032). Order links are `SHOP3_PUBLIC_URL` plus `/v1/orders/<id>`.
## MCP tools and the merchant descriptor

Any MCP client can use the shop at `/mcp` (Streamable HTTP, no login; ADR 0015). Six tools:

| Tool | Input | Returns |
| --- | --- | --- |
| `search_products` | optional `query`, `kind` (`goods` or `nft`), `max_price_minor` (goods) or `max_price_base` (NFTs); never both prices | `{"products":[...]}` as `GET /v1/products` returns them, each with an absolute `image_url` built from `SHOP3_PUBLIC_URL`. An NFT carries `purchase_url` |
| `get_product` | `product_id` | One product |
| `create_checkout_session` | `items` (`product_id`, optional `quantity`), optional `idempotency_key` (a random UUID) | The session, in the same ACP body as REST |
| `update_checkout_session` | `checkout_session_id`, and one or more of `items`, `buyer` and `fulfillment_details.address` (as on REST), optional `idempotency_key` | The updated session |
| `get_checkout_session` | `checkout_session_id` | The session |
| `get_order` | `order_id` | The order, as `GET /v1/orders/{id}` returns it |

Paying is not a tool, so a card number, a payment token or a signed payment never passes through a model. The server's instructions tell a client to hand the session ID to its payment tool, which completes the session over REST, and to buy an NFT by calling its `purchase_url` with an x402 client. A session made over MCP can be read and completed over REST, and the other way round. A call with the same `idempotency_key` and arguments runs once. Errors a caller can fix come back as tool errors in plain words.

`GET /v1/merchant` is public and says who the shop is, so a payer can check it before paying:

```sh
curl http://127.0.0.1:8082/v1/merchant
# {"name":"Shop3","merchant_id":"SHOP30000000001","category":"5651","payment_provider":"mock","checkout":{"base_url":"http://localhost:8082","api_version":"2026-04-17"},"mcp_url":"http://localhost:8082/mcp"}
```

When the chain is configured (`SHOP3_CHAIN_RPC_URL`) it also has an `x402` block: `{"network":"eip155:31337","asset":"0x...","pay_to":"0x...","deliver_to":true}`. `deliver_to` says a purchase accepts a delivery address, so a gateway paying for an agent can name the owner.
## The pages and the bag

The shop serves pages in a shared design system (ADRs 0036, 0052): `GET /` is the front page; `/shop?kind=goods|nfts&sort=name|low|high` is the grid; `/products/{id}` is one product, with an "Add to bag" form for goods; `/orders/{id}` is one order, whose status line refreshes until it settles; `/bag` is the bag a person pays from. The pages are built with `templ`, and their generated `internal/web/*_templ.go` files are committed (`make gen` rebuilds them). htmx 2.0.11, the design tokens, the product pictures and the Inter and JetBrains Mono fonts are vendored under `internal/web/static` and embedded, so the pages load nothing from another origin (ADRs 0029 and 0036). The pages show no token, key, payer, wallet or buyer contact data; an order's page shows only where its goods ship.

A visitor's bag is the open checkout session of their page session (ADR 0037), so the catalog sets every price and total, as for any checkout. The page session is a row of `page_sessions` and a cookie, `shop3_page`, holding the session's ID and an HMAC of it keyed with `SHOP3_PAGE_KEY`: `HttpOnly`, `SameSite=Strict`, `Path=/`, and `Secure` when `SHOP3_PUBLIC_URL` is https. There is no login.

| Route | Does |
| --- | --- |
| `GET /bag` | The bag: its lines, total, the "Ship to" address form and, once the bag has an address, the card form. A bag left 15 minutes without a change is cleared, and the page says so |
| `GET /bag/quote` | JSON bounds for the card token: `merchant_id`, `checkout_session_id`, `amount_minor`, `currency` and `expires_at` (four minutes ahead). `409 not_ready` for an empty bag or one without an address |
| `POST /bag` | Form `product_id`, `key`: one more of a goods product. 303 to `/bag` |
| `POST /bag/remove` | Form `product_id`, `key`: drops that product's line. 303 to `/bag` |
| `POST /bag/address` | Form `name`, `line_one`, `line_two`, `city`, `state`, `postal_code`, `country`, `key`: the bag's address, checked as on the API. 303 to `/bag`; a bad field shows the bag again with a 400, a sentence and the typed values |
| `POST /bag/pay` | Form `token`, `key`: the same payment step as the complete API route. Approved: 303 to the order. Declined or refused: the bag again with a sentence, still open for another card |

Every `POST` carries a hidden `key`, made at each render, and runs once per key (ADR 0021). A test checks that the Bag page's card inputs have no name and that its POST routes refuse card fields (acceptance P3). `http.CrossOriginProtection` refuses a cross-site `POST` with 403, and the cookie's `SameSite=Strict` keeps it off cross-site requests. Any form field outside the route's own is a 400, so no shop route takes a card field.

The card never reaches the shop (ADR 0038). The card inputs have no `name` and sit in no form. `static/bag.js` asks `/bag/quote` for the bounds, clears the inputs, posts the card to the acquirer's `payment_tokens` with a new `Idempotency-Key` per click, and puts only the token into the pay form. With the mock that call goes to `/mock-acquirer` on the shop's own origin; with `network-sim` it goes to `SHOP3_ACQUIRER_BROWSER_URL`, whose origin network-sim must allow. Without JavaScript the page says the card step needs it.
## Acquirers

`SHOP3_ACQUIRER` picks the acquirer: `mock` (the default) or `network-sim`. Both speak one HTTP contract, [`internal/api/acquirer.openapi.yaml`](../internal/api/acquirer.openapi.yaml), which the shop calls through one interface in `internal/acquirer`. Five POST operations: `payment_tokens` (the payer swaps a card for a one-time token; no shop key), then `authorizations`, `reversals`, `captures` and `refunds` (the shop, with `Authorization: Bearer <SHOP3_ACQUIRER_API_KEY>`). Every call needs an `Idempotency-Key`. Amounts are cents (`amount_minor`) and the currency is uppercase.

The contract file is a byte-for-byte copy of Drizzle and Pour's (ADRs 0014 and 0043). It also describes three rules for a browser's `payment_tokens` call: an origin check, a CORS preflight and a rate limit per client address. `network-sim` enforces them. The built-in mock does not, because it is served from the shop's own origin.

### The built-in mock

With `SHOP3_ACQUIRER=mock` the shop serves the acquirer under `/mock-acquirer`, so it runs with nothing else installed (ADR 0014). The shop calls its own mock through its handler in process, not over a socket (ADR 0023); the same handler serves payers, who get their token there.

Test cards, one per rule. A decline is `200` with `approved: false`; a refused token is `422 token_rejected`.

| Card number | Authorization answers |
| --- | --- |
| `4000000000000002` | Approved, `00`, with an approval code |
| `4000000000000010` | Declined, `51` insufficient funds |
| `4000000000000028` | Declined, `61` over limit |
| `4000000000000036` | Declined, `57` not permitted |
| `4000000000000044` | Declined, `62` restricted |
| `4000000000000051` | Declined, `91`: the issuer never answered. Replied at once and stored under the key, so a repeat gets `91` again |

Any other card number is `422 invalid_card`. The mock keeps no card number: its token table holds only a hash of each token, and the stored reply used for repeats holds the token until it expires.

### Against network-sim

`SHOP3_ACQUIRER=network-sim` points the shop at Drizzle's simulated card network instead of the mock (ADR 0034). It is the same HTTP client, so the shop mounts no `/mock-acquirer`; a payer gets a token from `network-sim` itself, at `SHOP3_ACQUIRER_URL` plus `/v1/acquirer/payment_tokens`. The merchant is `SHOP30000000001`.

```sh
SHOP3_ACQUIRER=network-sim SHOP3_ACQUIRER_URL=http://127.0.0.1:8091 go run ./cmd/shop3
```

A `503` or a lost reply from `network-sim` is `acquirer_unavailable`: nothing is stored under the key, and the reconciler resends the same request under the same key. A refusal such as `422 token_rejected` or `404 not_found` is the acquirer's answer and is not retried.

**Payouts (ADR 0051).** `network-sim` pays each merchant one USDC transfer per settled business day and lists them at `GET /v1/acquirer/payouts`. While a shipped order waits, the reconciler asks for the payouts over the orders' business dates; a `confirmed` payout (the transfer ten blocks deep) marks the orders whose capture lifecycle IDs it lists `settled`, once, and the order page shows "Paid out <amount> on <date>" with the transfer hash. The amount is the whole day's payout. The shop sets nothing for this: the payout goes to the shop's own wallet (`SHOP3_WALLET_ADDRESS`). Drizzle's side is set by `DRIZZLE_NETWORK_SIM_MERCHANT_PAYOUTS` (`SHOP30000000001=0x...`, default the shop's development wallet) and `DRIZZLE_NETWORK_SIM_SETTLEMENT_KEY` (empty turns payouts off). The shop's own Compose does not start `network-sim`, so set them in Drizzle's stack; a testnet shop with another `SHOP3_WALLET_ADDRESS` must put that address in the variable. A `network-sim` without the route (404) or with payouts off leaves orders `shipped`, and the shop stays healthy. The built-in mock pays nobody.

## NFTs over x402

Each NFT's `purchase_url` is `POST /v1/nfts/{id}/purchase`, protected by x402 version 2 with the `exact` scheme. It takes no `Idempotency-Key`: a signed payment is its own key. An optional body `{"deliver_to": "0x..."}` names who receives the NFT; by default it is the payer.

```sh
curl -i -X POST http://127.0.0.1:8082/v1/nfts/cat-02/purchase
# HTTP/1.1 402 Payment Required
# PAYMENT-REQUIRED: <base64 JSON: x402Version 2, resource, accepts[scheme exact, network eip155:31337, asset, amount, payTo, extra {name, version}]>
```

The client signs an EIP-3009 authorization for `amount` to `payTo`, using the token's name and version from `extra`, and repeats the request with a base64 JSON `PAYMENT-SIGNATURE` header. The shop checks, in order: the header's shape and version; scheme, network and asset are the ones it offered; the recipient is its wallet; the value is the price; the window is open (`validAfter` < now < `validBefore`, both strict); and the signature is 65 bytes with a low `s` and recovers to `from`. A failed check answers `402` with the offer again and the check's error code (`invalid_exact_evm_payload_recipient_mismatch`, ...) in both the header's `error` field and the body, and records nothing. A header that does not decode, or has the wrong version or shape, is `400` with its code. A payment that passes is recorded with its order in one transaction, then settled and minted:

| Case | Answer |
| --- | --- |
| Settled and minted within 20 seconds | `200` with a `PAYMENT-RESPONSE` header (base64 of `{success, transaction, network, payer}`) and the receipt: `order_id`, `payment_id`, `token_id`, `settle_tx`, `mint_tx`, `deliver_to`, `permalink_url` |
| Not finished in 20 seconds | `202` with `order_id`, `payment_id`, `status` and `permalink_url`; `PAYMENT-RESPONSE` only once the payment has settled. The reconciler finishes it, and `GET /v1/orders/{id}` shows the token |
| The same signed payment again, for the same product and address | The stored receipt, byte for byte, even after the authorization's window closed and when copies arrive together. The signature must still check out: a payer's address alone buys no receipt |
| The same signed payment for another product or address | `409 payment_already_used` |
| A new payment once the payer has bought `SHOP3_NFT_LIMIT_PER_ADDRESS` today, or the shop has sold `SHOP3_NFT_LIMIT_PER_DAY` today (UTC days) | `409 sold_out_today` with `Retry-After` set to the seconds until UTC midnight. Nothing is recorded or sent. A failed payment does not count, and a repeat of a recorded payment still gets its receipt |
| Settled, but the mint failed 10 times | `202` with `status: "mint_failed"`, the `PAYMENT-RESPONSE` of the settlement and no receipt. The money is kept and the order stays `paid`; the reconciler stops, and a person mints it by hand (ADR 0047). Once the cause is fixed, the operator sets the payment back to `status = 'settled'` with `mint_attempts = 0`; the reconciler then mints it, or delivers the token already minted for it |
| The chain refused the settlement (the payer is short, or the window closed first) | `402` with the reason, read from the token's custom error or from Circle's USDC revert string, (`insufficient_funds`, `invalid_transaction_state`, ...) in the offer's `error` field and the body, and a `PAYMENT-RESPONSE` with `success: false`. The payment is failed and its order canceled. A repeat gets the same `402` |

The limits are counted over the recorded payments, inside the transaction that records a new one and under a Postgres advisory lock, so concurrent purchases cannot pass a cap together and a restart forgets nothing. The offer without a payment also answers `409 sold_out_today` once the day's total is at the cap; that check takes no lock and only spares the buyer a signature.

A reconciler (at start and every 5 seconds) finishes what a crash or a 202 left open. It asks the token whether the authorization was used and the NFT contract whether the payment minted, so neither step can run twice. A payment still unsettled within 15 seconds of its `validBefore` is not sent, and is failed only once the chain's own clock is past `validBefore`, because an earlier transaction may still mine. A used authorization counts as paid only if the transaction that used it moved the full price to the shop. A failed mint counts toward the cap of 10 only when the NFT contract shows no token for the payment and the shop wallet has nothing in flight; a wait never counts. The tenth ends the payment `mint_failed` with one error-level log line naming the payment. One shop process runs per wallet: a second would only waste gas. A payment whose step fails (an RPC error, say) is skipped by the reconciler for 5 seconds, then 10, doubling to at most 5 minutes; a success ends the wait, a payment waiting on the chain does not start one, and a repeat request still tries at once. The wait is kept in memory, so a restart tries again at once (ADR 0047).

`GET /v1/nfts/metadata/{tokenId}` serves ERC-721 metadata (`name`, `description`, `image`). The product comes from the chain (`productOf`); a valid answer is cached in process, up to 4096 tokens, so a repeat request makes no RPC call. An unminted token and an RPC error are not cached, and the catalog name is read live. The cache does not survive a restart, which is fine for one replica. The `image` is the cat's picture on the shop, `SHOP3_PUBLIC_URL` plus its catalog path; a product the catalog no longer lists, or one without a picture, gets an SVG of its number inlined as a `data:` URI. An unknown or malformed token is 404.
## Configuration

Configuration is by environment variable; [`env.example`](../env.example) lists them. Compose also reads `SHOP3_HTTP_PORT`, `SHOP3_PG_PORT` and `SHOP3_ANVIL_PORT` to choose the host ports.

| Variable | Default | Meaning |
| --- | --- | --- |
| `SHOP3_DATABASE_URL` | `postgres://shop3:shop3@localhost:5434/shop3?sslmode=disable` | Postgres connection URL. The shop never prints it |
| `SHOP3_HTTP_PORT` | `8082` | Port the shop listens on, and the host port Compose publishes |
| `SHOP3_PG_PORT` | `5434` | Host port Compose publishes Postgres on (Compose only) |
| `SHOP3_ANVIL_PORT` | `8547` | Host port Compose publishes Anvil on (Compose only) |
| `SHOP3_CHAIN_RPC_URL` | empty | The chain's JSON-RPC URL. It may carry an API key, so it is never printed. Set, the shop reads the token's name and version at start and serves the NFT purchase route; empty, that route is off. Compose sets it to its own Anvil |
| `SHOP3_TOKEN_ADDRESS` | local MockUSDC | The USDC token the shop is paid in |
| `SHOP3_WALLET_ADDRESS` | Anvil account 3 | The shop's own wallet, which receives the USDC |
| `SHOP3_WALLET_KEY` | none | The private key of `SHOP3_WALLET_ADDRESS` (64 hex digits). Required with `SHOP3_CHAIN_RPC_URL`; the shop exits at start if it is not that wallet's key. Never printed |
| `SHOP3_NFT_ADDRESS` | `0x057e...8544` | The ShopNFT contract the shop mints from |
| `SHOP3_NFT_LIMIT_PER_ADDRESS` | `3` | NFT sales one payer may make each UTC day, 1 to 10000 |
| `SHOP3_NFT_LIMIT_PER_DAY` | `50` | NFT sales in total each UTC day, 1 to 10000 |
| `SHOP3_CHAIN_LOG_RANGE` | `100` | The most blocks one `eth_getLogs` call spans (1 to 100000); public RPCs limit it (Base's public RPC allows 200) |
| `SHOP3_MAX_GAS_GWEI` | `5` | The highest gas price the shop wallet pays, in whole gwei (1 to 10000). Above it nothing is sent and the purchase waits (ADR 0047) |
| `SHOP3_API_KEYS` | empty | Comma-separated bearer keys for the checkout routes. Empty leaves them open; required when `SHOP3_ENV=hosted`. `/mcp` takes no key, only the address limit |
| `SHOP3_MERCHANT_ID` | `SHOP30000000001` | The merchant ID, 1 to 15 characters, published in each session |
| `SHOP3_MERCHANT_NAME` | `Shop3` | The shop's name, 1 to 100 characters, published by `GET /v1/merchant` |
| `SHOP3_MCC` | `5651` | The merchant category code, four digits |
| `SHOP3_ACQUIRER` | `mock` | `mock` or `network-sim`; published in each session as the payment provider. `network-sim` calls Drizzle's simulated network at `SHOP3_ACQUIRER_URL` and mounts no `/mock-acquirer` |
| `SHOP3_ACQUIRER_URL` | none | `network-sim`'s base URL, before `/v1/acquirer`. Required with `network-sim`, http or https; ignored for the mock. Never logged |
| `SHOP3_ACQUIRER_BROWSER_URL` | `SHOP3_ACQUIRER_URL` | Where the Bag page's script sends the card with `network-sim`, when the browser reaches it by another name than the shop does. The shop warns at start when it is unset. Never logged |
| `SHOP3_ACQUIRER_API_KEY` | a development value | The shop's merchant API key at the acquirer. The mock accepts it, and so does network-sim's default setup. Never logged |
| `SHOP3_PAGE_KEY` | none | Signs the Bag page's cookie. Required, at least 32 characters. `env.example` and Compose carry a development value to replace for anything but local use. Never logged |
| `SHOP3_ADMIN_KEY` | none | Bearer key for the ship and refund routes and the test hazard routes. Empty: they answer 401 to everyone. Never logged |
| `SHOP3_SHIP_DELAY` | `10` | Whole seconds a paid goods order waits before the shop ships it |
| `SHOP3_PUBLIC_URL` | `http://localhost:8082` | The shop's address as a payer sees it (http or https, no trailing slash). Order permalinks, NFT purchase URLs and the descriptor start with it |
| `SHOP3_ENV` | `local` | `local` keeps every development default; `hosted` refuses them ([below](development.md#hosted-mode)) |
| `SHOP3_RATE_LIMIT_PER_MINUTE` | `60` | Tokens a page session spends a minute on the limited routes; one client address gets five times as many. `0` turns the limits off |
| `SHOP3_TRUST_PROXY` | `0` | `1` reads the client address from the rightmost `X-Forwarded-For` entry, and lets `/mcp` accept the public `Host` behind a proxy on the same host. Set it only behind a proxy that appends the header |
| `SHOP3_PURGE_EVERY_MINUTES` | `10` hosted, off locally | Minutes between purges; `0` is off |

The standard `OTEL_EXPORTER_OTLP_ENDPOINT` is honoured: traces are exported only when it is set.
