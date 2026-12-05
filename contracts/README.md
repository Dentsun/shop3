# Contracts

Two contracts for the local chain. The reasoning is in [ADR 0016](../docs/adr/0016-contracts-mockusdc-and-shopnft.md).

## MockUSDC

`src/MockUSDC.sol` is a USDC stand-in: an ERC-20 with 6 decimals, open mint and EIP-3009 `transferWithAuthorization`, so a payer can sign an authorization that the shop submits and pays the gas for. It is one file with no imports, a copy of the one in Allowance (the two must stay identical so a combined setup can share one token). Open mint means anyone can create tokens. Never deploy it to a public chain.

| Member | Behaviour |
| --- | --- |
| `name()`, `symbol()`, `version()`, `decimals()` | `USDC`, `USDC`, `2`, `6` |
| `totalSupply()`, `balanceOf`, `allowance`, `transfer`, `approve`, `transferFrom` | standard ERC-20 |
| `mint(address,uint256)` | anyone may call |
| `DOMAIN_SEPARATOR()` | EIP-712 domain `USDC` / `2`, from the current chain ID and the contract address |
| `transferWithAuthorization(from,to,value,validAfter,validBefore,nonce,v,r,s)` | valid only when `validAfter < now < validBefore`; anyone may submit it |
| `authorizationState(authorizer,nonce)` | `true` once the nonce is used |

Not included: `receiveWithAuthorization`, `cancelAuthorization`, `permit`, contract-wallet signatures, roles. A zero recipient reverts with `InvalidRecipient` on transfers.

## ShopNFT

`src/ShopNFT.sol` is an OpenZeppelin ERC-721 (v5.7.0) named `Shop3 Receipt Stamp`, symbol `STAMP`, owned by the shop's wallet.

| Member | Behaviour |
| --- | --- |
| `mint(to, productId, paymentId)` | Owner only. Mints the next token to `to`, returns its ID, and refuses a `paymentId` it has seen with `PaymentAlreadyMinted`. Uses `_mint`: a delivery contract cannot block the order |
| `tokenOfPayment(paymentId)` | The token the payment bought; `0` when none (IDs start at 1) |
| `productOf(tokenId)` | The catalog product the token was sold as. The catalog slug `stamp-NN` maps to the number `NN` |
| `tokenURI(tokenId)` | The base URI given at deploy, then the token ID: `<SHOP3_PUBLIC_URL>/v1/nfts/metadata/<tokenId>` |
| event `Minted(tokenId, paymentId, to, productId)` | `tokenId`, `paymentId` and `to` are indexed |

## Tests

```bash
make test-contracts   # builds an image, then runs forge fmt --check and forge test inside it
```

`make test-int` runs this too. `forge-std` (tests only) and OpenZeppelin are git submodules under `contracts/lib/`, checked out by the make targets on a fresh clone. One test while iterating:

```bash
docker run --rm --entrypoint forge shop3-contracts-test test -vvv --match-test test_P2
```

## On the local chain

`make up` runs `deploy/compose/deploy-contracts.sh` once per start. It skips a contract that is already there, and fails with a message when the code at an address differs from the build (run `make down`, then `make up`).

| What | Address | Deployed by |
| --- | --- | --- |
| MockUSDC | `0x5FbDB2315678afecb367f032d93F642f64180aa3` | Anvil account 0, its first transaction. Skipped when `SHOP3_TOKEN_ADDRESS` is set |
| ShopNFT | `0x057ef64E23666F000b34aE31332854aCBd1c8544` | Anvil account 3, the shop's wallet, its first transaction |

Account 3 is `0x90F79bf6EB2c4f870365E785982E1f101E93b906`; it holds test ETH from Anvil and pays gas for mints. Read and mint with `cast` inside the Anvil container:

```bash
docker compose -f deploy/compose/compose.yml exec -T anvil cast call 0x057ef64E23666F000b34aE31332854aCBd1c8544 "name()(string)"
docker compose -f deploy/compose/compose.yml exec -T anvil cast send --unlocked --from 0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266 0x5FbDB2315678afecb367f032d93F642f64180aa3 "mint(address,uint256)" 0x15d34AAf54267DB7D7c367839AAf71A00a2C6A65 5000000
```
