#!/usr/bin/env bash
# Base Sepolia smoke test, run by hand (ADR 0011, ADR 0026): deploys ShopNFT from the shop's wallet, starts the shop
# against Circle's testnet USDC, and has the sample buyer buy one NFT with a second wallet. Passes when the USDC
# reached the shop's wallet, the NFT is at the buyer's address, and the same payment sent again returned the stored
# receipt (the buyer checks that last part itself).
#
# Everything comes from the environment; see contracts/README.md. Keys reach Docker by name (-e NAME), never as a
# command-line value, and nothing here prints them.
set -eu -o pipefail
cd "$(dirname "$0")/.."
export MSYS_NO_PATHCONV=1 # Git Bash on Windows would otherwise rewrite the arguments that look like paths

fail() { echo "smoke-testnet: $*" >&2; exit 1; }

for name in SHOP3_CHAIN_RPC_URL SHOP3_TOKEN_ADDRESS SHOP3_WALLET_ADDRESS SHOP3_WALLET_KEY BUYER_WALLET_KEY; do
  [ -n "${!name:-}" ] || fail "set $name first (see contracts/README.md, section Base Sepolia)"
done
export SHOP3_CHAIN_RPC_URL SHOP3_TOKEN_ADDRESS SHOP3_WALLET_ADDRESS SHOP3_WALLET_KEY BUYER_WALLET_KEY

readonly CHAIN_ID=84532
readonly BUYER_MIN_USDC=2000000 # the buyer's price ceiling, in base units
readonly FOUNDRY_IMAGE=ghcr.io/foundry-rs/foundry:v1.10.1
readonly DEPLOY_IMAGE=shop3-contracts-deploy
readonly PROJECT=shop3-smoke
readonly SHOP_PORT=${SHOP3_HTTP_PORT:-8082}
readonly PG_PORT=${SHOP3_PG_PORT:-5434}
COMPOSE="docker compose -f deploy/compose/compose.yml -p $PROJECT"

# Containers cannot reach the host's loopback by that name, so a local fork is addressed through the host gateway.
ETH_RPC_URL=${SHOP3_CHAIN_RPC_URL/\/\/127.0.0.1/\/\/host.docker.internal}
ETH_RPC_URL=${ETH_RPC_URL/\/\/localhost/\/\/host.docker.internal}
export ETH_RPC_URL
DOCKER_RUN=(docker run --rm --add-host host.docker.internal:host-gateway -e ETH_RPC_URL)

cast() { "${DOCKER_RUN[@]}" --entrypoint cast "$FOUNDRY_IMAGE" "$@"; }
# address_of KEY_ENV_NAME prints the address of the key held in that variable; the key stays inside the container.
address_of() { "${DOCKER_RUN[@]}" -e "$1" --entrypoint sh "$FOUNDRY_IMAGE" -c "cast wallet address --private-key \"\$$1\""; }
uint() { awk '{print $1}'; }
lower() { tr '[:upper:]' '[:lower:]'; }

shop_pid=
work=$(mktemp -d)
cleanup() {
  [ -z "$shop_pid" ] || kill "$shop_pid" 2>/dev/null || true
  $COMPOSE down -v >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

echo "== Preflight"
chain=$(cast chain-id) || fail "the RPC did not answer chain-id: is SHOP3_CHAIN_RPC_URL right and reachable?"
[ "$chain" = "$CHAIN_ID" ] || fail "the RPC reports chain $chain, not Base Sepolia ($CHAIN_ID)"
[ "$(cast code "$SHOP3_TOKEN_ADDRESS")" != 0x ] || fail "SHOP3_TOKEN_ADDRESS has no contract on chain $CHAIN_ID"
echo "token: $(cast call "$SHOP3_TOKEN_ADDRESS" 'name()(string)') version $(cast call "$SHOP3_TOKEN_ADDRESS" 'version()(string)') (the shop reads the same two values for its signing domain)"
shop=$(address_of SHOP3_WALLET_KEY) || fail "SHOP3_WALLET_KEY is not a private key"
[ "$(echo "$shop" | lower)" = "$(echo "$SHOP3_WALLET_ADDRESS" | lower)" ] || fail "SHOP3_WALLET_KEY does not belong to SHOP3_WALLET_ADDRESS"
buyer=$(address_of BUYER_WALLET_KEY) || fail "BUYER_WALLET_KEY is not a private key"
[ "$(cast balance "$shop")" != 0 ] || fail "the shop wallet $shop has no Base Sepolia ETH for gas: fund it from a faucet"
buyer_usdc=$(cast call "$SHOP3_TOKEN_ADDRESS" 'balanceOf(address)(uint256)' "$buyer" | uint)
[ "$buyer_usdc" -ge "$BUYER_MIN_USDC" ] || fail "the buyer wallet $buyer holds $buyer_usdc USDC base units, needs $BUYER_MIN_USDC: use Circle's faucet"
echo "shop $shop, buyer $buyer (USDC $buyer_usdc)"

echo "== ShopNFT"
nft=${SHOP3_NFT_ADDRESS:-}
if [ -n "$nft" ]; then
  [ "$(cast code "$nft")" != 0x ] || fail "SHOP3_NFT_ADDRESS has no contract on chain $CHAIN_ID"
  [ "$(cast call "$nft" 'owner()(address)' | lower)" = "$(echo "$shop" | lower)" ] || fail "the ShopNFT at SHOP3_NFT_ADDRESS is not owned by the shop wallet"
  echo "reusing the ShopNFT at $nft"
else
  export NFT_BASE_URI="http://127.0.0.1:$SHOP_PORT/v1/nfts/metadata/"
  docker build -q --target deploy -t "$DEPLOY_IMAGE" -f deploy/compose/contracts.Dockerfile . >/dev/null || fail "building the contracts image failed"
  deployed=$("${DOCKER_RUN[@]}" -e SHOP3_WALLET_KEY -e SHOP3_WALLET_ADDRESS -e NFT_BASE_URI --entrypoint sh "$DEPLOY_IMAGE" -c \
    'forge create src/ShopNFT.sol:ShopNFT --private-key "$SHOP3_WALLET_KEY" --broadcast --constructor-args "$SHOP3_WALLET_ADDRESS" "$NFT_BASE_URI"') \
    || fail "forge create failed (gas? RPC?): $deployed"
  nft=$(echo "$deployed" | sed -n 's/^Deployed to: \(0x[0-9a-fA-F]\{40\}\).*/\1/p')
  [ -n "$nft" ] && [ "$(cast code "$nft")" != 0x ] || fail "no ShopNFT found after forge create: $deployed"
  echo "deployed ShopNFT at $nft (set SHOP3_NFT_ADDRESS to reuse it on the next run)"
fi
export SHOP3_NFT_ADDRESS=$nft

echo "== The shop"
exe=$(go env GOEXE)
go build -o "bin/shop3-smoke$exe" ./cmd/shop3 || fail "building the shop failed"
SHOP3_PG_PORT=$PG_PORT $COMPOSE up -d --wait postgres >/dev/null || fail "postgres did not start: is a make up stack on port $PG_PORT? run make down first"
SHOP3_DATABASE_URL="postgres://shop3:shop3@127.0.0.1:$PG_PORT/shop3?sslmode=disable" SHOP3_HTTP_PORT=$SHOP_PORT \
  SHOP3_PUBLIC_URL="http://127.0.0.1:$SHOP_PORT" "./bin/shop3-smoke$exe" >"$work/shop.log" 2>&1 &
shop_pid=$!
for _ in $(seq 60); do
  curl -sf "http://127.0.0.1:$SHOP_PORT/readyz" >/dev/null && break
  kill -0 "$shop_pid" 2>/dev/null || { tail -n 20 "$work/shop.log" >&2; fail "the shop stopped at start (is port $SHOP_PORT taken?)"; }
  sleep 1
done
curl -sf "http://127.0.0.1:$SHOP_PORT/readyz" >/dev/null || { tail -n 20 "$work/shop.log" >&2; fail "the shop is not ready after 60 seconds"; }

before=$(cast call "$SHOP3_TOKEN_ADDRESS" 'balanceOf(address)(uint256)' "$shop" | uint)
echo "shop USDC before: $before"

echo "== The buyer"
go run ./examples/buyer -shop "http://127.0.0.1:$SHOP_PORT" -nft-only | tee "$work/buyer.out" \
  || { tail -n 20 "$work/shop.log" >&2; fail "the buyer failed (the shop's log tail is above)"; }

echo "== Evidence"
price=$(sed -n 's/.* costs \([0-9][0-9]*\) base units.*/\1/p' "$work/buyer.out")
read -r token_id minted_to < <(sed -n 's/^   token \([0-9][0-9]*\) minted to \(0x[0-9a-fA-F]*\),.*/\1 \2/p' "$work/buyer.out") || true
[ -n "$price" ] && [ -n "${token_id:-}" ] || fail "could not read the price and token from the buyer's output"
after=$(cast call "$SHOP3_TOKEN_ADDRESS" 'balanceOf(address)(uint256)' "$shop" | uint)
owner=$(cast call "$nft" 'ownerOf(uint256)(address)' "$token_id")
echo "shop USDC after: $after (price $price)"
echo "ownerOf($token_id) = $owner (buyer $buyer)"
echo "shop ETH balance now: $(cast balance "$shop")"
[ $((after - before)) -eq "$price" ] || fail "the shop's USDC rose by $((after - before)), not the price $price"
[ "$(echo "$owner" | lower)" = "$(echo "$buyer" | lower)" ] && [ "$(echo "$minted_to" | lower)" = "$(echo "$buyer" | lower)" ] || fail "the NFT is not at the buyer's address"
echo "PASS: USDC in the shop's wallet, NFT $token_id at the buyer, a repeat of the payment returned the stored receipt"
