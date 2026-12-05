---
status: accepted
---

# x402 version 2, the exact scheme: the 402 and the verification

Picked by Claude on Denton's delegation, 2026-12-05.

An NFT costs USDC and is bought over x402: the buyer signs an EIP-3009 authorization, the shop checks it, then (next task) settles it on chain and mints. This ADR covers the first half: the offer, the parse and the checks. The local chain has no hosted facilitator, so the shop does what a facilitator does for a seller, with no x402 library (the protocol is a few JSON shapes and one EIP-712 hash).

Names were checked on 2026-12-05 against the published protocol (`coinbase/x402`, `specs/x402-specification-v2.md`, `specs/transports-v2/http.md` and `specs/schemes/exact/scheme_exact_evm.md`) and against Allowance's wallet, which signs what the shop verifies.

## Decision

**Offer.** `POST /v1/nfts/{id}/purchase` with no `PAYMENT-SIGNATURE` header answers `402` with a `PAYMENT-REQUIRED` header: base64 of `{x402Version: 2, error, resource {url, description}, accepts: [{scheme: "exact", network: "eip155:<chain>", amount, asset, payTo, maxTimeoutSeconds: 60, extra {name, version}}]}`. `amount` is the price in USDC base units as a string. `extra` is the token's own EIP-712 name and version, read with `name()` and `version()` when the shop starts; so is the chain ID (`eth_chainId`). The shop stops at start if the RPC or the token does not answer, rather than failing every payment later. With `SHOP3_CHAIN_RPC_URL` unset the route is off and the descriptor has no `x402` block. The body is the shop's usual `{"error", "message"}`; the protocol leaves the body to the server. An unknown, inactive or non-NFT product is `404` before any offer.

**Payment.** The client repeats the request with `PAYMENT-SIGNATURE`: base64 of `{x402Version: 2, accepted {scheme, network, asset, ...}, payload {signature, authorization {from, to, value, validAfter, validBefore, nonce}}}`. Numbers are decimal strings, the nonce is `0x` and 32 bytes of hex, the signature is 65 bytes with `v` 27 or 28. The route takes no `Idempotency-Key`; the signed payment's (payer, nonce) is its key.

**Checks, in the order the shop's design fixes** (the protocol lists its own order for facilitators; the shop's is cheaper first and ends at the database):

| # | Check | Code on failure |
| --- | --- | --- |
| 1 | scheme is `exact` | `invalid_scheme` |
| 2 | network is the offered chain | `invalid_network` |
| 3 | asset is the offered token | `invalid_payment_requirements` |
| 4 | `authorization.to` is the shop's wallet | `invalid_exact_evm_payload_recipient_mismatch` |
| 5 | `value` equals the price | `invalid_exact_evm_payload_authorization_value_mismatch` |
| 6 | `validAfter` < now, strictly | `invalid_exact_evm_payload_authorization_valid_after` |
| 7 | now < `validBefore`, strictly | `invalid_exact_evm_payload_authorization_valid_before` |
| 8 | the signature recovers to `from` | `invalid_exact_evm_payload_signature` |
| 9 | this (payer, nonce) was never accepted | `payment_already_used` |

Steps 1 to 3 are the offer's scheme, chain and token, and run before the authorization is parsed, so a payment for another scheme or chain gets its own code; 6 and 7 are the time window. The window is strict at both ends because MockUSDC and Circle's token are. A signature is accepted only in the form the token's `ecrecover` accepts: 65 bytes, `v` 27 or 28, `s` in the low half of the curve order (the token reverts on a high `s`, so accepting one would make a payment that can never settle), recovered address equal to a non-zero `from`. The digest is the EIP-712 hash of `TransferWithAuthorization` under the domain `{name, version, chainId, verifyingContract}`; a test checks it against a vector Foundry produced outside this code.

**Failure answers.** A failed check is `402` with the offer again; the failed check's code is in the header's `error` field and in the body's `error`; a request with no payment header at all gets `payment_required` in both. The `payment_already_used` code is the shop's own: the protocol names no code for a repeated nonce. A header that is not a payment at all (not base64, not JSON of the right shape, wrong `x402Version`, a malformed address, number or nonce) is `400 invalid_payload` or `400 invalid_x402_version`, which is the protocol's mapping for a malformed payload; it is not one of the checks. Nothing is written for any failed check.

**Check 9 is the insert.** `payments` gets the x402 columns (`payer`, `nonce`, `product_id`, `deliver_to`, `amount_base`) and a unique constraint on (payer, nonce). A payment that passes checks 1 to 8 is stored with `insert ... on conflict do nothing`; zero rows inserted is check 9 failing. A select first would let twenty concurrent copies all pass. Payer and nonce are stored in lower case, so another spelling of one signed payment is the same payment. `product_id` and `deliver_to` (the payer unless the body names another address) are stored now because the settle task must tell an identical repeat from the same payment for another product or address.

**Interim answers, replaced by the settle task.** This task stops after recording. A payment that passes is answered `202 {"payment_id", "status": "pending"}` with no `PAYMENT-RESPONSE` header, so no client takes it for a delivery. A repeat of the same signed payment is `402 payment_already_used`; the settle task turns that into the stored receipt when product and address match, and `409` when they differ. The order row is not made yet either: the order and the payment are meant to commit together, and the settle task makes the order in `Record`'s transaction. Until then a recorded payment is only a pending `payments` row that nothing settles.

Superseded by ADR 0024.

**Schema.** Migration `00005`: `session_id` and `amount_minor` become nullable, because an x402 payment has no session and is priced in base units, and a check ties each rail to its own columns (a card row has no x402 columns and an x402 row has no session, no `_minor` amount and no payment token). No `0` is ever stored in a `_minor` column for an x402 payment (the shop never converts one unit to the other). The `idempotency_key` column, still unique and not null, holds `x402:<payer>:<nonce>` for these rows. The status stays `pending`; the settle task adds the others.

**Descriptor.** `GET /v1/merchant` gains the `x402` block ADR 0015 deferred: `{network, asset, pay_to, deliver_to: true}`, filled from the same terms the 402 uses, so the two cannot disagree.

**Configuration.** `SHOP3_CHAIN_RPC_URL` (empty turns the route off; never printed, because hosted RPC URLs carry API keys), `SHOP3_TOKEN_ADDRESS` (default the local MockUSDC) and `SHOP3_WALLET_ADDRESS` (default Anvil account 3, the shop wallet of ADR 0016). Compose sets the RPC URL to its own Anvil and passes `SHOP3_TOKEN_ADDRESS` through. The shop's signing key arrives with the settle task.

**Dependency.** `github.com/ethereum/go-ethereum` v1.17.11, the version Drizzle and Allowance pin. Packages used: `crypto` (Keccak-256, public-key recovery), `common`, `common/math`, `common/hexutil`, `accounts/abi` (decode `name()` and `version()`) and `ethclient` (`eth_chainId`, `eth_call`). Docs: https://pkg.go.dev/github.com/ethereum/go-ethereum (read 2026-12-05). Adding it keeps the module's `go` line at 1.25.4 and builds with `CGO_ENABLED=0`.

## Considered Options

- **An x402 library or a hosted facilitator.** Rejected: the local chain has no facilitator, and the checks are what the shop's tests need to see and break one at a time.
- **`apitypes.TypedData` for the EIP-712 hash.** It would avoid hand-written hashing, at the cost of a generic engine for one fixed message. Rejected for 15 lines checked against an external vector (and the same hash is what Allowance's wallet builds).
- **Check 9 as a select before the insert.** Rejected, see above.
- **A `402` for a malformed header.** The shop's design says any failed check is a 402; a header that is not a payment is not a check. Rejected for `400`, the protocol's own mapping, so a client can tell "fix your request" from "pay again".
- **Making the order in this task.** Rejected: it needs the order's x402 columns and the receipt, which belong with settling; the payment row alone already holds the one thing that must be unique.
- **Reading the chain ID from configuration.** Rejected: the RPC knows it, and a wrong configured value would only show up as signatures that never verify.

## Consequences

- A recorded payment is not settled until the settle task lands; running only this task, an accepted payment leaves a `pending` row and the payer's authorization unused.
- The shop needs a reachable chain RPC at start when `SHOP3_CHAIN_RPC_URL` is set, and the deploy step finished (Compose orders this).
- `deliver_to` is not part of the signature; anyone who holds the signed header can name another address, so the header must only travel over TLS (the shop's known limit, unchanged).
- The window check is strict and leaves no margin for settle latency, so an authorization that is close to expiry can be accepted as a pending row that can never settle. ADR 0024 settles this: the shop stops submitting within 15 seconds of `validBefore` and fails such a payment only once the chain's own clock is past `validBefore`.
- The check codes are the protocol's strings, so an x402 client that understands them can react; `payment_already_used` is the one exception.
