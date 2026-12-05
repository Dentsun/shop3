#!/bin/sh
# Deploys MockUSDC (unless SHOP3_TOKEN_ADDRESS names a token) and ShopNFT to Anvil, each once.
# ETH_RPC_URL comes from the environment and is read by cast and forge. Both accounts are Anvil defaults,
# unlocked, so no private key appears in the repo.
set -eu

DEPLOYER=0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266
# The deployer's first transaction on a fresh Anvil always creates the contract here.
MOCK_USDC=0x5FbDB2315678afecb367f032d93F642f64180aa3
# Anvil account 3: the shop's wallet. Allowance's examples use account 1, so a shared Anvil keeps them apart.
SHOP_WALLET=0x90F79bf6EB2c4f870365E785982E1f101E93b906
# The wallet's first transaction creates ShopNFT here, whatever other accounts have sent.
SHOP_NFT=0x057ef64E23666F000b34aE31332854aCBd1c8544
base=${SHOP3_PUBLIC_URL:-http://localhost:8082}
NFT_BASE_URI="${base%/}/v1/nfts/metadata/"

# Neither contract has immutables, so the code at its address matches the built one byte for byte.
deploy_once() { # name source:Contract deployer address constructor-args...
  name=$1 target=$2 from=$3 address=$4
  shift 4
  code=$(cast code "$address")
  if [ "$code" != "0x" ]; then
    if [ "$code" != "$(forge inspect "$target" deployedBytecode)" ]; then
      echo "code at $address differs from the built $name: run make down, then make up" >&2
      exit 1
    fi
    echo "$name already deployed at $address (constructor arguments, such as the base URI, were fixed at first deploy: run make down after changing SHOP3_PUBLIC_URL)"
    return
  fi
  forge create "$target" --unlocked --from "$from" --broadcast "$@"
  if [ "$(cast code "$address")" = "0x" ]; then
    echo "no contract at $address after deploying $name: the deployer had already sent a transaction, so the address differs. Run make down, then make up" >&2
    exit 1
  fi
  echo "$name deployed at $address"
}

if [ -n "${SHOP3_TOKEN_ADDRESS:-}" ]; then
  if [ "$(cast code "$SHOP3_TOKEN_ADDRESS")" = "0x" ]; then
    echo "SHOP3_TOKEN_ADDRESS has no contract on this chain" >&2
    exit 1
  fi
  TOKEN=$SHOP3_TOKEN_ADDRESS
  echo "using the token at SHOP3_TOKEN_ADDRESS, MockUSDC not deployed"
else
  TOKEN=$MOCK_USDC
  deploy_once MockUSDC src/MockUSDC.sol:MockUSDC "$DEPLOYER" "$MOCK_USDC"
fi

# --constructor-args takes everything after it, so it goes last.
deploy_once ShopNFT src/ShopNFT.sol:ShopNFT "$SHOP_WALLET" "$SHOP_NFT" --constructor-args "$SHOP_WALLET" "$NFT_BASE_URI"

echo "token $TOKEN, ShopNFT $SHOP_NFT"
