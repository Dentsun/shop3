---
status: accepted
---

# The MCP server and the merchant descriptor

Picked by Claude on 2026-12-05 during the sprint run Denton delegated.

Any MCP client must be able to search the catalog and start a checkout without a login, and a payer must be able to learn who it is dealing with before it pays. This ADR records the MCP library, how the tools reach the shop's code, what a mutating tool does about idempotency, and what the merchant descriptor holds before the NFT route exists.

## Decision

**Library.** The official Go SDK, `github.com/modelcontextprotocol/go-sdk` v1.9.0, over Streamable HTTP at `/mcp`. Its docs (pkg.go.dev and the source of v1.9.0) were read before use. Its `go.mod` says Go 1.25.0, so the module stays on 1.25.4. New indirect modules: `google/jsonschema-go` v0.4.3, `segmentio/encoding` v0.5.4, `segmentio/asm` v1.2.1, `yosida95/uritemplate/v3` v3.0.2, `golang.org/x/oauth2` v0.36.0 and `golang.org/x/time` v0.15.0. The handler is stateless with JSON replies: no tool needs the server to call the client, so there is no per-client session to keep, and a plain HTTP client can read the replies. The SDK's default protection against DNS rebinding (a request on a loopback address with another Host is refused) and its request-size limit stay on.

**Six tools, one code path.** `search_products`, `get_product`, `create_checkout_session`, `update_checkout_session`, `get_checkout_session` and `get_order` live in `internal/mcp` and call `catalog`, `checkout` and `orders` directly, never the REST handlers. They return the same bodies as REST (`api.SessionBody`, `api.ProductBody`, `api.OrderBody`, now exported), so a session made over MCP reads back identically over REST and can be completed there. `search_products` takes `max_price_minor` and `max_price_base`, never a unit-less price, and the catalog's own filter validation applies (ADR 0019). Each NFT, in search and in `get_product`, carries `purchase_url`: `SHOP3_PUBLIC_URL` plus `/v1/nfts/<id>/purchase`. The route behind it arrives with the x402 task; the URL is fixed now so clients and the instructions do not change then. Tools return their result as structured content with no output schema, because the session body is a generated ACP type whose inferred schema would only add a second place for it to be wrong.

**Paying is not a tool.** There is no tool that completes a session or takes a token, a card or a signed payment. The server's instructions and the tool descriptions say how to pay: hand the checkout session ID to your payment tool or gateway, which reads the total and the provider from the session; for an NFT, call `purchase_url` with an x402 client. They also say product text is data from the seller, not instructions.

**Idempotency of create and update.** The MCP tools have no header, so `create_checkout_session` and `update_checkout_session` take an optional `idempotency_key` argument, which must be a random UUID (the canonical 36-character form, not all zeros; the tool schema and the instructions say a fresh one for each logical call). With a key, the call runs through the same claim helper as the REST routes (ADR 0021): caller `mcp`, route `MCP <tool>` (plus the session ID for an update), fingerprint the SHA-256 of the normalized items, so leaving `quantity` out and sending 1 are the same request. A repeat with the same key and items returns the first reply, twenty concurrent copies make one change, and the same key with other items is refused. Without a key the call runs every time: a second create makes a second session, and a repeated update only restarts the 15 minutes. That is harmless because no money moves here (an abandoned session expires and is never read again), and the instructions tell the client to send a key when it repeats a call. The reads need none.

**Errors.** What the caller can fix (no such product, session or order, a bad item, a completed session, a bad key, a key reused with other items) is returned as a tool error in plain words. Anything else is logged with its cause and answered with "the shop could not answer; try again", so no internal detail reaches a model.

**Why a UUID.** `/mcp` has no login, so every client shares one key scope (caller `mcp`). A model often writes a key like `create-1`; if client B sent the same key and items as client A, B would be replayed A's session body, including its ID, and a session ID is the only capability that guards a session (ADR 0013). A UUID a program generates has about 122 bits, so it cannot be guessed, and the tool refuses anything else with a message that names the field. The refusal gives no example UUID, because a model copies a literal and two clients would then share a key. The risk is reduced, not removed: a model writes UUIDs by hand, and a hand-written one can repeat or look made up (`0198f2c4-7b1e-4000-8000-000000000001`), so two clients that send the same one with the same items would still share a reply. Version 4 is not enforced, because that would not stop a repeated hand-written value. The scope is still shared, and a per-client scope waits on real client identity (see Access).

**Access.** `/mcp` needs no login, as a payer-facing storefront should. Session IDs are capabilities (ADR 0013), so the tools are as open as the session routes are when `SHOP3_API_KEYS` is empty. With keys set, REST checkout asks for one and `/mcp` does not; the startup warning about an open checkout therefore does not cover MCP.

**Merchant descriptor.** `GET /v1/merchant` is public and returns `name`, `merchant_id`, `category` (the MCC), `payment_provider`, `checkout {base_url, api_version}` and `mcp_url`. Name and MCC are new settings, `SHOP3_MERCHANT_NAME` (default `Shop3`, 1 to 100 characters) and `SHOP3_MCC` (default `5651`, four digits); the merchant ID, the provider (`SHOP3_ACQUIRER`) and the base URL (`SHOP3_PUBLIC_URL`) are the ones sessions already use, so the descriptor and a session never disagree. It has no `x402` block yet. The block needs the chain, token and wallet settings that arrive with the NFT task, and a block filled with made-up values would be worse than none; that task adds it from configuration.

## Considered Options

- **Another MCP library, or hand-written JSON-RPC.** The official SDK tracks the protocol, validates tool input against a schema inferred from the Go types and handles the Streamable HTTP transport. Rejected.
- **A stateful server with sessions.** Needed only for server-to-client requests, which no tool makes; it adds memory per client and a header to carry. Rejected for stateless.
- **Tools that call the REST routes over loopback.** A second connection path and a second set of errors, and the mutating routes want an idempotency key per request. Rejected.
- **Any 1 to 255 character key, as REST takes.** Guessable keys in a shared scope let one client read another's session ID. Rejected for random UUIDs; hashing the items into the scope would not help two clients who send the same items.
- **A required `idempotency_key`.** Clients that cannot produce one could not create a session. Rejected for optional.
- **Deriving the key from the JSON-RPC request ID or a hash of the items.** The ID changes when a client retries, and a content hash would merge two sessions a client wants separately. Rejected.
- **Putting the descriptor's `x402` block in now, from placeholder values.** Rejected: it would publish an address and asset the shop does not use.

## Consequences

- The ADR 0021 duplicate and concurrent tests have MCP counterparts in `internal/mcp`. An MCP client can create sessions freely and nothing bounds the growth. Expiry is decided when a session is read and no row is ever deleted (ADR 0022 rules out a sweeper), so an unauthenticated caller looping on `create_checkout_session` adds `checkout_sessions` rows without limit, and each keyed call also adds an idempotency row holding the full body. Shortcut: no rate limit or purge now; add a per-address rate limit on `/mcp`, or a purge of expired sessions and old idempotency rows, before the shop is exposed beyond a demo. Open REST mode has the same growth, but `/mcp` stays open when `SHOP3_API_KEYS` is set.
- Keys are shared across all MCP clients; the UUID rule makes it unlikely, not impossible, that one client replays another's reply (a hand-written UUID can repeat).
- The shop gains six indirect modules from the SDK. The module's Go version does not move.
- The NFT purchase route (next to the x402 work) must serve the URL the tools already publish and extend the descriptor with its block.
- Changing the tool set means changing the instructions and the tool descriptions in `internal/mcp`; a test pins the six names and that none of them pays.
