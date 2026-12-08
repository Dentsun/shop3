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
| `SHOP3_TOKEN_ADDRESS`, `SHOP3_WALLET_ADDRESS`, `SHOP3_NFT_ADDRESS` | The Base Sepolia USDC, the shop wallet and the deployed ShopNFT (ConfigMap patch). Required even with the NFT route off, because of the placeholder rule above |
| Ingress and TLS | Traefik routes the public host to Service `shop3`, port 8082. The shop trusts the rightmost `X-Forwarded-For` entry (`SHOP3_TRUST_PROXY=1` is in the base), so the proxy must append it and nothing else may reach the pod |
| network-sim allow-list | The origin of `SHOP3_PUBLIC_URL` for merchant `SHOP30000000001`, in `DRIZZLE_NETWORK_SIM_MERCHANT_ORIGINS` (for example `SHOP30000000001=https://shop.<host>`), or the browser's payment-token call is refused. The merchant key there must be the value of `SHOP3_ACQUIRER_API_KEY` |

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

`shop3-config` holds `SHOP3_ENV=hosted`, `SHOP3_HTTP_PORT=8082`, `SHOP3_MERCHANT_ID=SHOP30000000001`, `SHOP3_MERCHANT_NAME`, `SHOP3_MCC`, `SHOP3_ACQUIRER=network-sim` and `SHOP3_TRUST_PROXY=1`, plus the six placeholders, the mint limits `SHOP3_NFT_LIMIT_PER_ADDRESS=3` and `SHOP3_NFT_LIMIT_PER_DAY=50` (per UTC day) and the gas cap `SHOP3_MAX_GAS_GWEI=5`. Tuning variables (`SHOP3_RATE_LIMIT_PER_MINUTE`, `SHOP3_PURGE_EVERY_MINUTES`) keep the defaults of [hosted mode](../../../README.md#hosted-mode). The base holds no RPC URL or wallet key, so the NFT purchase route (x402) stays off until the Secret carries the RPC URL.

## Run it as the pod expects

- **One replica.** The rate limiter's state is in the process, so two replicas would each allow the full cap (ADR 0040). Do not scale it.
- **Shutdown.** `terminationGracePeriodSeconds` is 45: the shop drains requests for up to 25 s, waits up to 10 s for its reconcilers and takes 5 s to close up (ADR 0047), so the pod is not killed mid-payment.
- **Health.** `GET /healthz` says the process is up (liveness and the startup probe); `GET /readyz` also pings Postgres (readiness). Both are `httpGet` on port 8082: the image is Alpine and has no probe binary. The shop migrates and seeds before it listens, so until the database, role and Secret exist the pod restarts.
- **Security context.** Non-root uid 10001 (the Dockerfile's `shop3` user), read-only root filesystem, all capabilities dropped, no privilege escalation, the runtime's default seccomp profile. The shop writes no files, so there is no scratch volume.
- **Resources.** Requests 10m CPU and 64Mi; limit 256Mi, the same as Compose.
- **Not here.** No Ingress, TLS or hostnames, no Postgres, no migration Job, no Secret and no namespace object: they belong to Drizzle's deploy script and base. The Compose stack in `deploy/compose` runs the same image on one machine instead.

## Check it

```sh
make deploy-check   # kubectl kustomize deploy/k8s/shop3, then the Go test in test/deploy
make image          # docker build, tagged with the commit and :latest, no push
```

`go test ./test/deploy/...` reads the files directly and runs in `make test`; it needs no kubectl.
