---
status: accepted
---

# The Base Sepolia smoke script, and bounded log lookups

Picked by Claude on Denton's delegation (dependencies and small choices delegated, 2026-12-05). It amends one consequence of ADR 0011, which said the smoke task "changes no code path".

ADR 0011 decided that a by-hand Base Sepolia run proves the real-chain path. Writing it turned up one real-chain failure and two small design questions.

## The failure

The shop's reconciler finds a payment's settle transaction and a mint transaction by filtering logs, and the first version filtered from block 0. Base's public RPC (`sepolia.base.org`) answers a wider range with `eth_getLogs is limited to a 200 range` (checked on 2026-12-05: a span of 200 blocks is accepted, 201 is refused). Anvil has no such limit, which is why no earlier test saw it. Without a fix, a crash between a settlement and its record could never be recovered on the testnet.

## Decision

- **Log lookups walk back from the head in windows, newest first.** `logTx` reads the head, then queries windows of at most `SHOP3_CHAIN_LOG_RANGE` blocks (default 100, valid 1 to 100000, so a provider with a tighter or looser limit is a setting) until it finds the log or has looked back 10000 blocks, about five and a half hours on Base Sepolia. A miss is an error the reconciler retries; it never fails a payment, so a sale older than the lookback is stuck, not lost. Raise the lookback in code if that ever matters; it is a constant on purpose, because a miss is rare and costs up to 100 calls.
- **`make smoke-testnet` runs `scripts/smoke-testnet.sh`.** The RPC URL, the token address, both wallets' keys and the shop's address come from the environment, with no defaults, so nothing about a chain or a key is a constant in the repo. The script checks, naming the failing check: chain ID 84532, code at the token, the shop's key matching its address, ETH on the shop wallet, and at least 2 USDC on the buyer. It deploys `ShopNFT` with `forge create` from the Foundry image (keys reach Docker by name, never as a value), or reuses `SHOP3_NFT_ADDRESS` when set; builds the shop to `bin/`; starts only Compose's Postgres under the project `shop3-smoke`; runs the shop on the host against the chain; runs the buyer with `-nft-only`; and prints the shop's USDC before and after and `ownerOf` of the new token. It fails unless the USDC rose by exactly the price and the NFT is at the buyer's address. The buyer checks the third condition itself: the same payment sent again must return the stored receipt.
- **The buyer resends the same payment while the shop answers 202.** A public chain can take longer than the shop's 20 second budget for settle and mint. A repeat of the same payment never charges twice, so waiting this way is safe, and it is the stored-receipt behaviour the task tests.
- **Circle's testnet USDC address is documented, not coded.** `0x036CbD53842c5426634e7929541eC2318f3dCF7e` is from Circle's contract address page; on chain it answers `name()` `USDC`, `version()` `2` and `decimals()` 6, the signing domain MockUSDC copies. The shop reads both strings at start in any case.

## Options considered

- **Run the shop in Compose against the testnet.** Needs a second Compose file, a dependency override and the shop key in a container's environment. Rejected for a host process with the key in its own environment only.
- **A fixed lookback window with no setting.** One constant, but a node with a smaller limit would need a code change. Rejected for the one variable.
- **Start the lookup at ShopNFT's deploy block.** Never misses an NFT log, but the settle log is on Circle's token, deployed long before, so it would not bound that query. Rejected.
- **A Foundry install on the host.** Faster, but the repo already runs `forge` in an image (ADR 0016) and a second path would need its own testing.

## Consequences

- The dry run for the wallets that are not funded yet is an Anvil fork of Base Sepolia (`anvil --fork-url`, chain ID stays 84532) with the dev accounts as shop and buyer and USDC written into the buyer's balance slot. It ran the whole script against Circle's real USDC bytecode. A run with funded wallets still has to be done by hand once.
- Circle's token reverts with `Error(string)`, not MockUSDC's custom errors, so the shop maps every settlement revert on the testnet to `invalid_transaction_state`. The happy path is unaffected for buyers that sign `validAfter` 0, as the sample buyer does. The clock-lag wait from ADR 0024 (`CodeValidAfter`) never fires on Circle's token, so a payment whose `validAfter` is ahead of the latest block's timestamp is failed with `invalid_transaction_state` instead of waiting. Decoding `Error(string)` reverts is left for a later task.
- A payment or mint log older than the lookback stays unrecovered, and the reconciler retries it every tick at about 100 `eth_getLogs` calls (1 + 10000/100) each time until it is resolved. The miss shows in the log at error level as "NFT reconcile failed" with the payment id inside the error text.
- The S2.3 gap stays open: nothing gates resubmitting on `WalletIdle`, which costs gas only.
- A failed run can be a faucet or RPC problem; the script names the call that failed.
- The script leaves `bin/shop3-smoke` behind (git-ignored) and always removes its Compose project and data.
