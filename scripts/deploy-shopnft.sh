#!/usr/bin/env bash
# Deploys ShopNFT from the shop's wallet, run by hand (ADR 0016, ADR 0026); deploy/k8s/shop3/README.md, "Hosted NFT
# runbook", gives the order. The base URI is <SHOP3_PUBLIC_URL>/v1/nfts/metadata/ and cannot change after deploy.
# Refuses unless the chain is EXPECT_CHAIN_ID (default 84532, Base Sepolia), checks owner() after deploy, and prints
# the gas money the shop wallet needs. Informational lines go to stderr; stdout is one line, SHOP3_NFT_ADDRESS=<address>.
set -eu -o pipefail
cd "$(dirname "$0")/.."
. scripts/chain.sh

for name in SHOP3_CHAIN_RPC_URL SHOP3_WALLET_KEY SHOP3_WALLET_ADDRESS SHOP3_PUBLIC_URL; do
  [ -n "${!name:-}" ] || fail "set $name first (see deploy/k8s/shop3/README.md, Hosted NFT runbook)"
done
: "${EXPECT_CHAIN_ID:=84532}" "${SHOP3_MAX_GAS_GWEI:=5}" "${SHOP3_NFT_LIMIT_PER_DAY:=50}" "${RUNWAY_DAYS:=30}"
for name in EXPECT_CHAIN_ID SHOP3_MAX_GAS_GWEI SHOP3_NFT_LIMIT_PER_DAY RUNWAY_DAYS; do
  [[ ${!name} =~ ^[1-9][0-9]{0,11}$ ]] || fail "$name must be a whole number, got ${!name}"
done
export SHOP3_WALLET_KEY SHOP3_WALLET_ADDRESS
export NFT_BASE_URI="${SHOP3_PUBLIC_URL%/}/v1/nfts/metadata/"

# shortcut: settle gas is a ceiling, not measured: estimating transferWithAuthorization needs a payer's signed
# authorization. Replace it with gasUsed of the first testnet settle (cast receipt <settle_tx> gasUsed).
readonly SETTLE_GAS=100000

chain=$(cast chain-id) || fail "the RPC did not answer chain-id: is SHOP3_CHAIN_RPC_URL right and reachable?"
[ "$chain" = "$EXPECT_CHAIN_ID" ] || fail "the RPC reports chain $chain, not EXPECT_CHAIN_ID $EXPECT_CHAIN_ID: nothing deployed"
shop=$(address_of SHOP3_WALLET_KEY) || fail "SHOP3_WALLET_KEY is not a private key"
[ "$(echo "$shop" | lower)" = "$(echo "$SHOP3_WALLET_ADDRESS" | lower)" ] || fail "SHOP3_WALLET_KEY does not belong to SHOP3_WALLET_ADDRESS"
[ "$(cast balance "$shop")" != 0 ] || fail "the shop wallet $shop has no ETH on chain $chain for gas: fund it first"
[ -f contracts/lib/openzeppelin-contracts/contracts/token/ERC721/ERC721.sol ] \
  || fail "OpenZeppelin is not checked out: run git submodule update --init --depth 1 contracts/lib/openzeppelin-contracts"

echo "deploying ShopNFT on chain $chain from $shop, base URI $NFT_BASE_URI (fixed for good)" >&2
docker build -q --target deploy -t "$DEPLOY_IMAGE" -f deploy/compose/contracts.Dockerfile . >/dev/null || fail "building the contracts image failed"
deployed=$("${DOCKER_RUN[@]}" -e SHOP3_WALLET_KEY -e SHOP3_WALLET_ADDRESS -e NFT_BASE_URI --entrypoint sh "$DEPLOY_IMAGE" -c \
  'forge create src/ShopNFT.sol:ShopNFT --private-key "$SHOP3_WALLET_KEY" --broadcast --constructor-args "$SHOP3_WALLET_ADDRESS" "$NFT_BASE_URI"' 2>&1) \
  || fail "forge create failed (gas? RPC?): $(scrub "$deployed")"
nft=$(echo "$deployed" | sed -n 's/^Deployed to: \(0x[0-9a-fA-F]\{40\}\).*/\1/p')
[ -n "$nft" ] && [ "$(cast code "$nft")" != 0x ] || fail "no ShopNFT found after forge create: $(scrub "$deployed")"
[ "$(cast call "$nft" 'owner()(address)' | lower)" = "$(echo "$shop" | lower)" ] || fail "the ShopNFT at $nft is not owned by the shop wallet $shop"

# One real mint, simulated from the owner against the new contract: the same storage writes a sale makes.
mint_gas=$(cast estimate --from "$shop" "$nft" 'mint(address,uint256,bytes32)' "$shop" 1 "$(printf '0x%064x' 1)" | uint) \
  || fail "estimating a mint's gas failed"
awk -v settle="$SETTLE_GAS" -v mint="$mint_gas" -v per_day="$SHOP3_NFT_LIMIT_PER_DAY" -v gwei="$SHOP3_MAX_GAS_GWEI" -v days="$RUNWAY_DAYS" 'BEGIN {
  printf "fund the shop wallet with %.6f ETH: (settle %d + mint %d gas) x %d sales a day x %d gwei x %d days\n",
    (settle + mint) * per_day * gwei * days / 1e9, settle, mint, per_day, gwei, days
}' >&2
echo "the shop wallet holds $(cast balance --ether "$shop") ETH; ShopNFT at $nft, owned by $shop" >&2
echo "SHOP3_NFT_ADDRESS=$nft"
