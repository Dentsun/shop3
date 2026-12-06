---
status: accepted
---

# A by-hand Base Sepolia smoke test

Picked by Claude on Denton's delegation ("pickforme"), confirmed by Denton, 2026-12-04.

The NFT contract is meant for Anvil in tests and Base Sepolia (chain 84532) for demos, but no task ever deployed it there, so the claim that switching chains is configuration only was untested.

Task S2.5 adds `make smoke-testnet`, run by hand, never in `make test-e2e` or CI. It deploys `ShopNFT` to Base Sepolia from the shop's wallet, points the shop at Circle's testnet USDC through `SHOP3_TOKEN_ADDRESS` (the shop reads the token's signing domain from the token itself), and has the sample buyer buy one NFT with a second wallet holding faucet USDC. It passes when the USDC is in the shop's wallet, the NFT is at the buyer's address, and a second copy of the same payment returns the stored receipt. Allowance's matching task buys from this deployment.

Keys for the test wallets come from the local environment and are never committed. The RPC URL and the USDC address are configuration, never constants in code. Circle's faucet gives 20 testnet USDC per address every 2 hours, and the shop's wallet needs Base Sepolia ETH for gas from a faucet; both are filled by hand in a browser.

## Considered Options

- **A by-hand testnet task now (chosen).** Proves the real-chain path early, while a fix is cheap.
- **Leave it for Drizzle and Pour's demo milestone.** Less work now, but a real-chain bug (a signing domain, gas, an RPC limit) would surface right before a demo. Rejected.
- **Run it in CI.** Catches regressions automatically, but faucet limits and public RPC rate limits make it flaky, and CI would need funded keys. Rejected.

## Consequences

- One more pull request; the task changes no code path, only configuration and a script. Amended by ADR 0026: the task also bounds the reconciler's log lookups and adds `-nft-only` and 202 resends to the buyer.
- A failed run can be a faucet or RPC problem, not a bug; the script says which call failed.
