# Shop3 on Kubernetes

The Kustomize base Drizzle's deploy script layers an overlay on (ADR 0041). It holds a Deployment, a Service and a ConfigMap, nothing cluster-wide, no Ingress, no Job and no Secret. This page is the contract: what the script must supply, and what Shop3 promises in return. The base follows Drizzle's `deploy/k8s` (namespace `drizzle` from the kustomization, the single label `app: shop3`, `enableServiceLinks: false`, `shop3:latest` with `IfNotPresent`, requests and limits).

## It refuses to run as it stands

`kubectl apply -k deploy/k8s/shop3` creates a pod that does not start, twice over, on purpose:

- the three URLs and the three chain addresses (`SHOP3_TOKEN_ADDRESS`, `SHOP3_WALLET_ADDRESS`, `SHOP3_NFT_ADDRESS`) in `shop3-config` are `REPLACE_ME`, which the hosted check rejects, naming the variable (`SHOP3_ENV=hosted` is set in the base). It does so even with the NFT purchase route off, so an overlay always sets the addresses, to the real ones or, with the NFT route off, to any valid `0x` address (the local chain's addresses are refused once `SHOP3_CHAIN_RPC_URL` is set);
- the Secret `shop3-app` does not exist, and its five core keys are required, so the container stays in `CreateContainerConfigError`.

A deploy that skips either step fails visibly instead of running on a development default. `test/deploy` checks the first (every placeholder fails `config.Load`, and the base plus https URLs, addresses and the five core Secret keys passes it, with the chain on or off), and that no Secret value, development value (Anvil's account 3 key included), 64-hex string or PEM block is in the base.

Cross-repo ID `S.S7.9`, two halves for Drizzle's deploy script: (1) it treats `SHOP3_CHAIN_RPC_URL` and `SHOP3_WALLET_KEY`, the two chain keys of Secret `shop3-app` below, as optional; (2) it patches `SHOP3_TOKEN_ADDRESS`, `SHOP3_WALLET_ADDRESS` and `SHOP3_NFT_ADDRESS` in `shop3-config` the same way it patches the three URLs. While NFTs are deferred, any valid non-zero `0x` address that is not the local chain's passes. Until the script does (2), a hosted shop3 refuses to start on the `REPLACE_ME` addresses.

## What the script supplies

| What | Value |
| --- | --- |
| Image | `shop3:<git short SHA>` and `shop3:latest`, built by `make image` in the Shop3 repo (no push). The base names `shop3:latest` with `IfNotPresent`, so load it into the cluster's own store (`k3d image import`, `k3s ctr images import`) or retag it with a kustomize `images:` entry |
| Namespace | `drizzle`, created by Drizzle's base. The Shop3 base only sets it |
| Database | `shop3` on the platform Postgres (`postgres:5432` in the namespace), owned by a role named `shop3` with its own password. The shop runs its migrations at start (ADR 0018), so the role needs to own the database and its `public` schema. Drizzle's Postgres init scripts run only when the volume is first created, so a running one needs the role and database made by hand or by a Job in Drizzle's overlay |
| Secret `shop3-app` | Five required keys and two optional chain keys, all in the namespace `drizzle` (table below) |
| `SHOP3_PUBLIC_URL` | The shop's public https origin, for example `https://shop.<host>` (ConfigMap patch) |
| `SHOP3_ACQUIRER_URL` | network-sim's https base URL as the shop reaches it, before `/v1/acquirer`. In-cluster this is `http://network-sim:8091`, which the hosted check refuses: it must be https, so the script gives it the public address or terminates TLS in front of it |
| `SHOP3_ACQUIRER_BROWSER_URL` | network-sim's https base URL as a visitor's browser reaches it. The Bag page sends the card there directly |
| `SHOP3_TOKEN_ADDRESS`, `SHOP3_WALLET_ADDRESS`, `SHOP3_NFT_ADDRESS` | The Base Sepolia USDC, the shop wallet and the ShopNFT deployed by the [runbook](#hosted-nft-runbook) (ConfigMap patch). Required even with the NFT route off, because of the placeholder rule above |
| Ingress and TLS | Traefik routes the public host to Service `shop3`, port 8082. The shop trusts the rightmost `X-Forwarded-For` entry (`SHOP3_TRUST_PROXY=1` is in the base), so the proxy must append it and nothing else may reach the pod |
| network-sim allow-list | The origin of `SHOP3_PUBLIC_URL` for merchant `SHOP30000000001`, in `DRIZZLE_NETWORK_SIM_MERCHANT_ORIGINS` (for example `SHOP30000000001=https://shop.<host>`), or the browser's payment-token call is refused. The merchant key there must be the value of `SHOP3_ACQUIRER_API_KEY` |
| network-sim payouts | Shipped card orders become `settled` when network-sim pays the shop (ADR 0051). Its `DRIZZLE_NETWORK_SIM_MERCHANT_PAYOUTS` must name the shop's wallet for merchant `SHOP30000000001` (`SHOP30000000001=<SHOP3_WALLET_ADDRESS>`; the default is the development wallet, so a hosted shop with its own wallet sets it), and a settlement key must be set on network-sim, or the hosted Compose and the cluster leave payouts off and orders stay `shipped`. Nothing is set on the shop |

The overlay sets the URLs with a strategic-merge patch on ConfigMap `shop3-config`. Changing the ConfigMap does not restart the pod: run `kubectl -n drizzle rollout restart deployment/shop3` after it.

### Secret `shop3-app`

| Key | Holds |
| --- | --- |
| `SHOP3_DATABASE_URL` | `postgres://shop3:<password>@postgres:5432/shop3?sslmode=disable`. The hosted check refuses the development login `shop3:shop3` |
| `SHOP3_API_KEYS` | Comma-separated bearer keys for the checkout routes; at least one |
| `SHOP3_ADMIN_KEY` | Bearer key for the ship route; not the development value |
| `SHOP3_PAGE_KEY` | Signs the Bag page cookie; at least 32 characters, not the development value |
| `SHOP3_ACQUIRER_API_KEY` | The merchant key at network-sim; not the development value |
| `SHOP3_CHAIN_RPC_URL` | Optional. The https JSON-RPC URL of Base Sepolia; it can carry a provider key, so it is a Secret. Absent, the NFT purchase route is off. Present, the hosted check also refuses an RPC URL that is not https or that reaches the local chain (ID 31337) |
| `SHOP3_WALLET_KEY` | Optional. The private key of `SHOP3_WALLET_ADDRESS`, 64 hex digits. The shop refuses to start with an RPC URL and no key, naming the variable, and refuses Anvil's published key |

The Secret is named `shop3-app`, not `drizzle-app`: Drizzle's `make k8s-secrets` owns `drizzle-app` and rewrites it from its own env file.

## What the base sets

`shop3-config` holds `SHOP3_ENV=hosted`, `SHOP3_HTTP_PORT=8082`, `SHOP3_MERCHANT_ID=SHOP30000000001`, `SHOP3_MERCHANT_NAME`, `SHOP3_MCC`, `SHOP3_ACQUIRER=network-sim` and `SHOP3_TRUST_PROXY=1`, plus the six placeholders, the mint limits `SHOP3_NFT_LIMIT_PER_ADDRESS=3` and `SHOP3_NFT_LIMIT_PER_DAY=50` (per UTC day) and the gas cap `SHOP3_MAX_GAS_GWEI=5`. Tuning variables (`SHOP3_RATE_LIMIT_PER_MINUTE`, `SHOP3_PURGE_EVERY_MINUTES`) keep the defaults of [hosted mode](../../../docs/development.md#hosted-mode). The base holds no RPC URL or wallet key, so the NFT purchase route (x402) stays off until the Secret carries the RPC URL.

## Run it as the pod expects

- **One replica.** The rate limiter's state is in the process, so two replicas would each allow the full cap (ADR 0040). Do not scale it.
- **Shutdown.** `terminationGracePeriodSeconds` is 45: the shop drains requests for up to 25 s, waits up to 10 s for its reconcilers and takes 5 s to close up (ADR 0047), so the pod is not killed mid-payment.
- **Health.** `GET /healthz` says the process is up (liveness and the startup probe); `GET /readyz` also pings Postgres (readiness). Both are `httpGet` on port 8082: the image is Alpine and has no probe binary. The shop migrates and seeds before it listens, so until the database, role and Secret exist the pod restarts.
- **Security context.** Non-root uid 10001 (the Dockerfile's `shop3` user), read-only root filesystem, all capabilities dropped, no privilege escalation, the runtime's default seccomp profile. The shop writes no files, so there is no scratch volume.
- **Resources.** Requests 10m CPU and 64Mi; limit 256Mi, the same as Compose.
- **Not here.** No Ingress, TLS or hostnames, no Postgres, no migration Job, no Secret and no namespace object: they belong to Drizzle's deploy script and base. The Compose stack in `deploy/compose` runs the same image on one machine instead.

## Hosted NFT runbook

Turning on NFT sales in the hosted shop, by hand and in this order. Never paste a key into a chat, a log, a file in this repo or a command line: the commands below read it from your shell's environment and pass it to Docker by name.

The commands use Foundry's image. Set this up once per shell; `read -rs` keeps the RPC URL (it can carry a provider key) and the wallet key out of your history:

```sh
foundry() { docker run --rm -e ETH_RPC_URL -e SHOP3_WALLET_KEY --entrypoint sh ghcr.io/foundry-rs/foundry:v1.10.1 -c "$*"; }
read -rs SHOP3_CHAIN_RPC_URL && export SHOP3_CHAIN_RPC_URL ETH_RPC_URL=$SHOP3_CHAIN_RPC_URL
read -rs SHOP3_WALLET_KEY && export SHOP3_WALLET_KEY
```

1. **Settle the hosted URL first.** It is `SHOP3_PUBLIC_URL`, an https origin such as `https://shop.<domain>`. ShopNFT takes its base URI, `<SHOP3_PUBLIC_URL>/v1/nfts/metadata/`, in its constructor and has no setter (ADR 0016): wallets and marketplaces read every token's metadata from that address for good. A later host change needs a new ShopNFT, and the tokens already sold keep pointing at the old host.
2. **Make the shop wallet** with `docker run --rm --entrypoint cast ghcr.io/foundry-rs/foundry:v1.10.1 wallet new`, never Anvil's account 3 (the hosted shop refuses its key). Keep the key in your password store and, later, the Secret; export the address as `SHOP3_WALLET_ADDRESS`.
3. **Check the token.** Circle's testnet USDC is `0x036CbD53842c5426634e7929541eC2318f3dCF7e` (ADR 0026): `foundry 'cast call 0x036CbD53842c5426634e7929541eC2318f3dCF7e "name()(string)"'` prints `"USDC"`.
4. **Fund the wallet for the deploy** with a little Base Sepolia ETH from a faucet.
5. **Deploy ShopNFT** from the Shop3 repo, with `SHOP3_PUBLIC_URL` exported: `bash scripts/deploy-shopnft.sh`. It refuses a chain other than `EXPECT_CHAIN_ID` (84532 unless set) before it sends anything, checks that the key is the wallet's, deploys, checks `owner()` is the wallet, and prints `SHOP3_NFT_ADDRESS=<address>`.
6. **Top the wallet up** to the figure the script printed: the gas of one settlement and one mint, times `SHOP3_NFT_LIMIT_PER_DAY` (50) sales a day, times the cap `SHOP3_MAX_GAS_GWEI` (5 gwei), times `RUNWAY_DAYS` (30). It is a ceiling: the shop never pays above the cap, and Base Sepolia's price is usually far below it. The settlement's share is a fixed 100000 gas, since estimating one needs a buyer's signature; the mint's is measured on the new contract.
7. **Run a buyer** with `make smoke-testnet` and the new `SHOP3_NFT_ADDRESS` exported (the variables are in [contracts/README.md](../../../contracts/README.md#base-sepolia)), and keep its output. Run it before the hosted shop has the chain keys: two shops sending from one wallet race for its nonces.
8. **Configure the hosted shop.** Drizzle's overlay patches `SHOP3_TOKEN_ADDRESS`, `SHOP3_WALLET_ADDRESS` and `SHOP3_NFT_ADDRESS` into `shop3-config`, and the Secret `shop3-app` gains `SHOP3_CHAIN_RPC_URL` and `SHOP3_WALLET_KEY`. Confirm or change the limits there: 3 sales per payer and 50 in total per UTC day, gas cap 5 gwei. Then `kubectl -n drizzle rollout restart deployment/shop3`. The shop refuses to start, naming the variable, on a local address, Anvil's key, an http RPC URL or chain 31337.

### A stuck transaction

The shop sends nothing while one of its transactions is in flight, so one that never mines pauses every NFT sale (ADR 0047): purchases answer 202 and wait. After 10 minutes the shop logs `shop wallet transaction stuck` at error level, with the mined and pending nonces. Replace it with an empty transaction at the same nonce and a higher price:

```sh
foundry "cast nonce --block latest $SHOP3_WALLET_ADDRESS; cast nonce --block pending $SHOP3_WALLET_ADDRESS; cast gas-price"
foundry 'cast send --private-key "$SHOP3_WALLET_KEY" --legacy --nonce <the latest nonce> --gas-price <twice the gas price, in wei> <the wallet address> --value 0'
```

The first line prints the nonce of the stuck transaction (the latest count), the pending count and the price now. A node that answers `replacement transaction underpriced` wants a higher price: double it again. Once the replacement mines, the wallet is idle and the shop sends what was waiting. The canceled transaction is retried too: a mint always, a settlement while the buyer's stored authorization is still valid (otherwise the payment fails with no money moved).

### A stuck mint (`mint_failed`)

A payment that settled but failed to mint 10 times ends `mint_failed` (ADR 0047). The money is kept, the order stays `paid`, the purchase answers 202 with `status: "mint_failed"`, and the shop logs `NFT payment settled but its mint failed too often` with the payment ID and the last error. Fix the cause first, usually gas money in the wallet. Then, in `psql` on the `shop3` database (for example `kubectl -n drizzle exec -it <postgres pod> -- psql -U shop3 -d shop3`):

```sql
select id, product_id, deliver_to from payments where status = 'mint_failed';
update payments set status = 'settled', mint_attempts = 0, updated_at = now() where id = '<payment id>' and status = 'mint_failed';
```

The update hands the payment back to the reconciler, which mints it and delivers the order. To mint by hand instead, do it before the update, from the owner key, with the payment's own ID so it can never mint twice: the contract's `paymentId` is the 32 hex digits after `pay_`, left-padded with 32 zeros, and the product is the `NN` of `cat-NN`.

```sh
foundry 'cast send --private-key "$SHOP3_WALLET_KEY" <ShopNFT address> "mint(address,uint256,bytes32)" <deliver_to> <NN> 0x<32 zeros><the 32 hex digits>'
```

After the update the reconciler finds the token, reads the mint's transaction and records the delivery. It looks back 10000 blocks (about five and a half hours on Base Sepolia) for that transaction, so run the update soon after the mint.

## Check it

```sh
make deploy-check   # kubectl kustomize deploy/k8s/shop3, then the Go test in test/deploy
make image          # docker build, tagged with the commit and :latest, no push
```

`go test ./test/deploy/...` reads the files directly and runs in `make test`; it needs no kubectl.
