---
status: accepted
---

# Hosted NFT sales, and the daily mint limits

Decided by Denton, 2026-12-07 (sprint 6 grilling and approval). Builds on ADR 0040 (hosted mode), ADR 0024 (settle, mint and the reconciler) and ADR 0026 (Base Sepolia).

## Context

ADR 0040 made hosted mode refuse development defaults, and the hosted deployment leaves the NFT route off. The next step is to sell NFTs from the hosted shop on Base Sepolia. Every sale costs the shop wallet gas, and the route is open to anyone with an x402 wallet, so an unlimited route would let a stranger or a loop empty the wallet. Hosted also has to refuse a chain setup that is really a local default, and the public metadata route would otherwise put one RPC call per request on a provider key.

## Decision

- **Hosted chain settings.** With `SHOP3_CHAIN_RPC_URL` empty, hosted starts and the NFT route stays off. With it set, the route is on and every chain check applies, and the shop refuses to start, naming the variable (never its value), unless the URL is `https`, `SHOP3_WALLET_KEY` is set and is not the published Anvil key the local stack uses, and the token, wallet and ShopNFT addresses are set, are hex, and are not the local defaults. A `REPLACE_ME` placeholder anywhere in hosted config is refused by name. After the x402 terms are read at start, hosted also refuses chain ID 31337. Local runs keep every default.
- **Mint limits.** `SHOP3_NFT_LIMIT_PER_ADDRESS` (default 3) and `SHOP3_NFT_LIMIT_PER_DAY` (default 50), each 1 to 10000. Both are counted per UTC day over recorded x402 payments whose status is not `failed`, so a failed payment frees its slot. The count runs inside `record`, in the transaction that inserts the payment, after a transaction-level advisory lock on a fixed key, so concurrent purchases cannot pass the cap together. The payer is the lower-case address. `deliver_to` is not counted: the limit is on who pays. No table is added.
- **At the cap** the shop answers 409 `sold_out_today` with `Retry-After` set to the seconds until the next UTC midnight, and records nothing. The 402 offer answers the same 409 when the global count is at the cap; that read is a courtesy, not the authority. A request that repeats an earlier payment is never refused for the cap: the repeat path returns the stored receipt, so a recorded sale is never made to look refused.
- **The metadata route caches positive results.** A token's product never changes after its mint, so a successful `productOf` is kept in process, bounded in size, and a repeat request makes no RPC call. An unminted token is not cached, because it can be minted a moment later. The shop is one replica (ADR 0040), so in-process is enough.

## Considered Options

- **A counter row per day, with a purge.** One cheap read, but it needs a table, a purge job, and a reset rule that has to agree with a payment's failure. Rejected for a count over the payments that already exist: it survives a restart and a second replica with no new state.
- **Requiring the NFT route in hosted.** Simpler checks, but NFT sales may be deferred while goods are live. Rejected: an empty RPC URL is allowed, a placeholder is not.
- **Refusing a repeat at the cap too.** Simpler rule, but a buyer who already paid would lose the receipt for money that moved. Rejected.
- **Caching every metadata result, misses included.** Rejected: a token minted after a miss would look unminted until the entry expired.
- **A rate limit on the metadata route instead of a cache.** Rejected here: the cache removes the repeat cost, and the existing per-address limits (ADR 0040) already cover abuse of the route.

## Consequences

- The cap bounds the gas spent per day at the cap times the cost of one settle and one mint. The deploy script prints the funding figure.
- The count scans one UTC day of payments under a lock, which is fine at a cap of 50 and would need an index or a counter at far higher caps.
- A payment that later fails frees its slot, so the tokens minted in a day never exceed the cap, but the attempts can.
- A buyer can be refused just before UTC midnight and accepted just after; the answer says when to retry.
- Hosted refusals are checked at start, so a misconfigured deploy never serves a sale.
