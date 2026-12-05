---
status: accepted
---

# Contracts: MockUSDC, ShopNFT and the deploy step

Picked by Claude on Denton's delegation, 2026-12-05. Amends ADR 0009 (see Consequences).

The shop sells NFTs for USDC over x402. The local chain has no USDC and no NFT contract, so the stack deploys both. The payer's wallet signs an EIP-3009 authorization, the shop submits it and then mints, and a crash can happen between the two, so the mint must be safe to repeat (P2).

## Decision

**`MockUSDC`** is a byte-for-byte copy of Allowance's `contracts/src/MockUSDC.sol` (its commit 48a4bb0): ERC-20 with 6 decimals, open mint, EIP-3009 `transferWithAuthorization` with strict time bounds, EIP-712 domain `USDC` / `2`, no constructor arguments, no OpenZeppelin. The two repos keep it identical so a combined setup can share one token. Its tests are copied too.

**`ShopNFT`** is OpenZeppelin v5.7.0 `ERC721` plus `Ownable`, owned by the shop's wallet.
- `mint(address to, uint256 productId, bytes32 paymentId) onlyOwner returns (uint256 tokenId)`. A `paymentId` that already minted reverts with `PaymentAlreadyMinted`, before any state change, so a repeated call after a crash cannot create a second token. Token IDs are sequential from 1.
- It uses `_mint`, not `_safeMint`. The USDC has already moved when the shop mints, and `_safeMint` calls back into a contract recipient: a `deliver_to` contract whose hook reverts would make the paid order impossible to finish, and the reconciler would retry for ever. With `_mint` the token always lands. The cost is that a contract that cannot handle NFTs can hold one for good, which the buyer chose by naming it.
- Public `tokenOfPayment(paymentId)` (zero means not minted) and `productOf(tokenId)` let the reconciler and the metadata route read the chain without a join. Event `Minted(tokenId, paymentId, to, productId)` indexes the first three, so the reconciler can filter by payment.
- `tokenURI` is a base URI given at deploy plus the token ID: `<SHOP3_PUBLIC_URL>/v1/nfts/metadata/<tokenId>`. It is stored, not immutable, so the code at the address does not depend on constructor arguments. There is no setter: a changed public URL needs `make down` and `make up`.
- **Slug to `productId`:** the catalog slug `stamp-NN` maps to the integer `NN` (`stamp-07` is 7, `stamp-10` is 10). The number is already in the product's name and matches the purchase URL's example. The contract does not check it: the shop decides what is for sale. The mapping lives in the shop (S2.2 and S2.3), not on the chain.

**Accounts.** On Anvil, MockUSDC comes from account 0 (its first transaction, so always at `0x5FbD…0aa3`, as in Allowance). The shop's wallet is account 3, `0x90F7…b906`, prefunded by Anvil with test ETH; it deploys `ShopNFT` as its own first transaction, so the contract is always at `0x057e…8544` whatever other accounts have sent. That is also how the Base Sepolia smoke test (S2.5) will work, from the shop wallet. Account 1 is avoided because Allowance's examples use it as a payee; account 4 is the sample buyer. All sends use Anvil's unlocked accounts, so this task puts no private key in the repo. The shop's signing key arrives with the settle task (S2.3), as an environment variable holding Anvil's published key for account 3, never a testnet key. gitleaks flags a long hex value on a line whose name contains `key`, so that task must decide how to keep the literal off such a line.

**Deploy step.** One-shot Compose service `contracts-deploy` runs `deploy/compose/deploy-contracts.sh` after Anvil is healthy; the shop waits for it to finish. It deploys each contract only when there is no code at its address, fails with a message when the code differs from the build (neither contract has immutables, so runtime code compares byte for byte with `forge inspect`), and skips `MockUSDC` when `SHOP3_TOKEN_ADDRESS` is set, after checking that the address has code. The base URI comes from `SHOP3_PUBLIC_URL`.

**Dependencies.**
- OpenZeppelin contracts v5.7.0 (commit `cab19933c33c2ad1d4c7a84864a3601dddfd16f3`), a git submodule at `contracts/lib/openzeppelin-contracts`. Docs: https://docs.openzeppelin.com/contracts/5.x/api/token/erc721 and https://docs.openzeppelin.com/contracts/5.x/api/access (read 2026-12-05).
- `forge-std` v1.17.0 (commit `f3dae6e6ee381f25eb6a246f7da9b85c91a68219`), a git submodule at `contracts/lib/forge-std`, used by tests only.
- `solc` 0.8.39 in `contracts/foundry.toml`. The OpenZeppelin remapping is `@openzeppelin/contracts/` to `lib/openzeppelin-contracts/contracts/`.

## Considered Options

- **`productId` from the catalog order, or from a hash of the slug.** The catalog order moves when the YAML is reordered, and a hash makes the number unreadable. Rejected for the `NN` in the slug.
- **Hand-written `ShopNFT` with a bare ERC-721.** Rejected: more code to get wrong than OpenZeppelin's audited base, and a second hand-written token.
- **`_safeMint`.** Rejected, see above.
- **Token ID derived from the payment ID.** No counter, but the metadata URL becomes a 78-digit number. Rejected for sequential IDs.
- **`ShopNFT` deployed by account 0 after MockUSDC.** Its address would move whenever anything else used account 0, which a shared Anvil does. Rejected for the shop wallet as deployer.
- **`forge install` for the libraries, as ADR 0009 says.** It cannot run inside a git worktree on Windows, and it hides the pin. Submodules added with git pin an exact commit.
- **Bind-mounting the repo into a `docker run` for forge.** Rejected, as in Allowance: path conversion on Windows and root-owned files on Linux. Tests run in an image.

## Consequences

- **Amends ADR 0009:** forge runs in an image built from `deploy/compose/contracts.Dockerfile` (no bind mount), and the Solidity libraries are submodules added with git, not `forge install`. The pinned Foundry image and the "nothing installed locally" rule stand.
- The deploy image copies only OpenZeppelin's `contracts/` directory, not its tests, docs or history.
- `make up`, `make test-e2e` and `make test-contracts` check the submodules out on a fresh clone (shallow). The first run needs the network, and so does `forge` for `solc`.
- `SHOP3_TOKEN_ADDRESS` takes effect only when the stack's own Anvil already holds that token: the deploy step's `ETH_RPC_URL` is fixed to the stack's `anvil`, and there is no chain-URL override yet. Today the only value that works is MockUSDC's own address on a re-run.
- Anvil's state is not persisted, so `make down` then `make up` redeploys both contracts at the same addresses.
- Changing `MockUSDC.sol` here means changing Allowance's copy in the same sprint.
