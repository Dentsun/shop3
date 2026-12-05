---
status: accepted
---

# Settle, mint and the reconciler

Picked by Claude on Denton's delegation, 2026-12-05. Completes the NFT purchase that ADR 0017 started; replaces its interim answers.

A payment that passed the checks is recorded with its order, settled on the chain (`transferWithAuthorization`, paid for by the shop wallet), minted (`ShopNFT.mint`) and answered. A crash can land between any two of those steps, and a payer may send the same signed payment many times, so every step must be safe to repeat (P2, P6). The checks and the offer stay as ADR 0017 has them.

Names were checked on 2026-12-05 against `coinbase/x402` `specs/x402-specification-v2.md` (`SettleResponse`: `success`, `transaction`, `network`, optional `errorReason` and `payer`; error reasons `insufficient_funds`, `invalid_transaction_state`, `unexpected_settle_error`, `settlement_pending`) and `specs/transports-v2/http.md` (`PAYMENT-RESPONSE` is base64 of the settlement JSON; a failed settlement is `402` with `success: false`, an empty `transaction` and an `errorReason`). Library pages read the same day: https://pkg.go.dev/github.com/ethereum/go-ethereum@v1.17.11/ethclient (`PendingNonceAt`, `TransactionReceipt`, `FilterLogs`, `CallContract`, `EstimateGas`, `SendTransaction`, `SuggestGasPrice`), `.../core/types` (`NewTx`, `LegacyTx`, `SignTx`, `LatestSignerForChainID`) and `.../accounts/abi` (`abi.JSON`, `Pack`, `Unpack`, the `Errors` and `Events` maps). No new dependency: go-ethereum is already in (ADR 0017).

## Decision

**One step function.** `Advance(paymentID)` takes a payment as far as it can go and is what both the request and the reconciler call.
- `pending`: read the token's `authorizationState(from, nonce)`. Used: find the transaction from the `AuthorizationUsed(authorizer, nonce)` log and record `settled`. Unused: if now plus 15 seconds (`settleMargin`) is not before `validBefore`, the payment is `failed` with `invalid_exact_evm_payload_authorization_valid_before` and the order `canceled`; otherwise submit. The 15 seconds cover the chain's clock running ahead of the shop's and the time a transaction takes to mine; it also settles the "near-expiry authorization" consequence ADR 0017 left open.
- A submission fails definitely only if it reverted (the gas estimate, which is the simulation, or a receipt with status 0) **and** `authorizationState` is still unused afterwards. A second submission can revert because the first one mined, so a revert on its own never cancels an order. A revert maps the token's custom error to an x402 code: `InsufficientBalance` to `insufficient_funds`, `AuthorizationExpired` and `AuthorizationNotYetValid` to the window codes of ADR 0017, `InvalidSignature` and `InvalidRecipient` to their ADR 0017 codes, anything else to `invalid_transaction_state` (the published name for "the transaction failed"). Any other error (RPC down, timeout, transport) is an unknown outcome: the row stays `pending` and the next pass asks the chain again.
- On success: `update payments set status = 'settled', settle_tx = ..., signature = null where id = $1 and status = 'pending'`, so a concurrent writer cannot move a row twice.
- `settled`: read `tokenOfPayment(paymentId)`. Non-zero: the mint happened; read the transaction from the `Minted` log (indexed by payment). Zero: submit `mint(deliver_to, productNumber, paymentId)`; any error re-reads `tokenOfPayment` before giving up, because a mined mint whose answer was lost looks the same as a failed one. Then one short transaction sets the payment `delivered` (with `mint_tx`) and the order `delivered` (with `token_id`), each conditional on its current status. A mint cannot fail the order: the money has moved, so a mint that keeps erroring stays `settled` and is retried (and logged with the payment ID) until it works.
- `paymentId` is the payment's UUID bytes (the 32 hex digits after `pay_`) left-padded to 32 bytes. `productNumber` is `NN` of `stamp-NN` (ADR 0016); any other slug is refused. A token ID that does not fit an `int64` is an error, never a wrap.

**The chain is the lock.** `authorizationState` and `tokenOfPayment` say what already happened, so a repeat, a second goroutine or a second process does nothing twice. Inside one process, an `inflight` set under a mutex keeps two goroutines from advancing the same payment: a reconciler that cannot claim a payment skips it, and a request that cannot claim it polls the row like a duplicate. No lease column or database lock is needed, and nothing is held across a chain call.

**No database transaction or pooled connection is held across a chain call or a poll.** Recording is one short transaction; every read after it takes a connection for one statement. With a 4-connection pool, twenty concurrent copies of one payment finish (the test pins this).

**Recording.** One transaction: `insert into payments ... on conflict do nothing` (the unique (payer, nonce) is still the single point where a payment is accepted), then the order (`ord_` plus a UUIDv7, kind `nft`, `paid`, the product's name and price copied at that moment, `total_base`, `deliver_to`) and the link from the payment to its order. Zero rows inserted means the payment was recorded before: the repeat path.

**Budget and answers.** The request runs Record and then Advance under `context.WithoutCancel(r.Context())` with a 20 second timeout (`DefaultSettleBudget`), so a client that hangs up never abandons half a payment.
- Delivered: `200`, `PAYMENT-RESPONSE` `{success: true, transaction: <settle tx>, network, payer}` and the receipt `{order_id, payment_id, status, product_id, token_id (decimal string), settle_tx, mint_tx, deliver_to, permalink_url}`.
- Out of budget: `202 {order_id, payment_id, status, permalink_url}`; `PAYMENT-RESPONSE` is added only if the payment has settled (a mint that is slow), never for a settlement that is not confirmed. The reconciler finishes the rest and `GET /v1/orders/{id}` shows it.
- Failed settlement: `402` with the reason in the offer's `error` field and the body's `error` (the offer is sent again, so a client can pay with a new authorization), and a `PAYMENT-RESPONSE` `{success: false, errorReason, transaction: "", network, payer}`. The reason is stored in `payments.response_code`.
- Every `200` and `402` is rendered from the rows read back after the work, never from in-memory values, so a repeat is byte-identical to the first answer.

**Repeats.** The same signed payment again is read by (payer, nonce). A different `product_id` or `deliver_to` (compared lower-case, with the omitted body resolved to the payer) is `409 payment_already_used` with no detail about the other purchase. The same: `delivered` is the stored receipt, `failed` the stored `402`, anything else is driven or polled to the same 20 seconds, then `202`.
- A repeat must work after the authorization's window closed, so the window check cannot come first. `Verify` is unchanged for a first sight; when it refuses with only the two window codes, the handler runs `VerifyIgnoringWindow` (scheme, chain, token, recipient, value and signature, no window). If that passes and a payment is stored for (payer, nonce), the repeat path answers; otherwise the original window refusal stands. No lookup ever happens before the signature has checked, so a payer's address alone buys no receipt.

**The reconciler** runs at start and every 5 seconds (the cadence of ADR 0023). One query lists x402 payments that are `pending` or `settled`; each is advanced with a 30 second timeout; errors are joined and one failing payment never stops the others. It makes the x402 branches of the reconciler table: an unsettled payment is settled, expired or recorded as already settled, and a settled one is minted or recorded as already minted.

**The stored signature.** `payments.signature` holds the signed authorization only while the payment is `pending`, because only the settle step needs it. A check ties it: for an x402 row, signature present if and only if status is `pending`. It is cleared in the same statement that settles or fails the payment. It is never logged; chain errors are logged with the payment ID only, and an RPC error is cut down to its operation so a node URL (which may carry an API key) never reaches a log or a reply.

**The wallet.** `SHOP3_WALLET_KEY` is the private key of `SHOP3_WALLET_ADDRESS`. It is required when `SHOP3_CHAIN_RPC_URL` is set, kept out of `String`, `GoString` and `LogValue`, and never echoed in an error; the shop derives the address and refuses to start unless it equals `SHOP3_WALLET_ADDRESS`. `SHOP3_NFT_ADDRESS` defaults to where the shop wallet's first deployment lands on a fresh Anvil (ADR 0016). One in-process sequencer (a one-slot channel taken with `select` on the context, not a bare mutex) holds the nonce read, the signature, the send and the receipt wait, so two payments never race for a nonce; "one confirmation" is a mined receipt, polled every 100 ms until the context ends. Transactions are legacy (`SuggestGasPrice`) with 20 percent headroom over the estimate.
- Compose passes Anvil's published account 3 key (`0x7c85...07a6`, for `0x90F7...b906`; a unit test derives the default wallet address from it). It is public in Foundry's documentation and never a testnet key. gitleaks flags a long hex value on a `*_KEY` line, so the repository has a `.gitleaks.toml` that extends the default rules and allows exactly that one value; any other key still fails the scan.

**Schema.** Migration `00006`: `orders` gets `total_base`, `deliver_to` and `token_id`, and `checkout_session_id` and `total_minor` become nullable, with a per-kind check (goods need the session and the minor total and have no NFT column; NFT orders need the base total and the address, and have no session and no minor total, so no `0` is ever stored in a `_minor` column). `payments` gets `valid_after`, `valid_before` (decimal text, because `validBefore` may be near 2^256), `signature`, `settle_tx` and `mint_tx`; its status check widens to `pending`, `settled`, `delivered`, `failed` plus the card values, each rail with its own values. The rail check is `not valid`, because x402 rows from the interim step have no bounds; the migration marks those rows `failed` (they never settled and cannot, having no signature stored).

**Known limits.**
- Double submission: if a slow first transaction is still pending when a retry submits again, both are sent. The second wastes gas and reverts; the revert is re-read against `authorizationState` and never cancels the order.
- One process, one wallet. A second shop process on the same wallet would race for nonces and only waste gas; the chain's idempotence keeps it correct.
- The log filters start at block 0. That is instant on Anvil and not on a public node, which limits the block range of a log query. The Base Sepolia smoke test (S2.5) must bound the range (the deploy block) before the shop runs there.
- The signed header is not bound to the delivery address (ADR 0017), unchanged.

## Considered Options

- **A lease column on `payments` (a worker id and an expiry).** Rejected: the chain already answers "did this happen", so a lease would only add a second, weaker truth and a clock to get wrong.
- **Postgres advisory locks keyed by the payment.** Rejected: they need a pooled connection held for the whole chain call, which is exactly what must not happen, and they add nothing the chain's idempotence does not give.
- **Holding the payment's row lock across the chain call.** Rejected for the same reason, and because twenty copies would each hold a connection while waiting, which a small pool cannot survive.
- **Storing a transaction hash before broadcasting.** The hash is known once the transaction is signed, so a crash after broadcast could be recovered from it. Rejected: `authorizationState` and the `Minted` log answer the same question without a write before every send, and a hash that was never broadcast proves nothing.
- **Failing a payment on any revert.** Rejected, see the double submission.
- **Failing the order when the mint keeps failing.** Rejected: the payer's money has moved, so only an operator can decide.
- **Sending `402` with only `PAYMENT-RESPONSE` for a failed settlement.** Rejected for both: the offer lets a client pay again with a new nonce.

## Consequences

- A request can take up to 20 seconds, and a 202 means "ask again or watch the order".
- A failed payment cannot be retried with the same signed authorization: the repeat returns the stored failure. The payer signs a new one (a new nonce).
- A payment that sits `settled` while the mint keeps erroring is retried every 5 seconds and logged each time with its payment ID.
- `payments` and `orders` rows are never swept.
- NFT orders are `paid`, then `delivered` or `canceled`. `Ship` and the goods reconciler ignore them.
