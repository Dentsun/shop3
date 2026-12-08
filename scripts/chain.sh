# Sourced by smoke-testnet.sh and deploy-shopnft.sh, after they cd to the repo root: Foundry's cast and forge, run in
# Docker against SHOP3_CHAIN_RPC_URL. Keys reach Docker by name (-e NAME), never as a command-line value.
export MSYS_NO_PATHCONV=1 # Git Bash on Windows would otherwise rewrite the arguments that look like paths

readonly FOUNDRY_IMAGE=ghcr.io/foundry-rs/foundry:v1.10.1
readonly DEPLOY_IMAGE=shop3-contracts-deploy

fail() {
  local me=${0##*/}
  echo "${me%.sh}: $*" >&2
  exit 1
}

# Containers cannot reach the host's loopback by that name, so a local chain is addressed through the host gateway.
# SHOP3_DOCKER_NETWORK instead joins a Compose network, where the chain has its service name (the e2e test).
ETH_RPC_URL=${SHOP3_CHAIN_RPC_URL:-}
ETH_RPC_URL=${ETH_RPC_URL/\/\/127.0.0.1/\/\/host.docker.internal}
ETH_RPC_URL=${ETH_RPC_URL/\/\/localhost/\/\/host.docker.internal}
export ETH_RPC_URL
DOCKER_RUN=(docker run --rm --add-host host.docker.internal:host-gateway -e ETH_RPC_URL)
[ -z "${SHOP3_DOCKER_NETWORK:-}" ] || DOCKER_RUN+=(--network "$SHOP3_DOCKER_NETWORK")

cast() { "${DOCKER_RUN[@]}" --entrypoint cast "$FOUNDRY_IMAGE" "$@"; }
# address_of KEY_ENV_NAME prints the address of the key held in that variable; the key stays inside the container.
address_of() { "${DOCKER_RUN[@]}" -e "$1" --entrypoint sh "$FOUNDRY_IMAGE" -c "cast wallet address --private-key \"\$$1\""; }
uint() { awk '{print $1}'; }
lower() { tr '[:upper:]' '[:lower:]'; }
# scrub hides the RPC URL, which can carry a provider key, in output that is echoed back.
scrub() {
  local text=$1
  [ -z "${SHOP3_CHAIN_RPC_URL:-}" ] || text=${text//"$SHOP3_CHAIN_RPC_URL"/<SHOP3_CHAIN_RPC_URL>}
  [ -z "$ETH_RPC_URL" ] || text=${text//"$ETH_RPC_URL"/<SHOP3_CHAIN_RPC_URL>}
  echo "$text"
}
