---
status: accepted
---

# The deploy contract for Drizzle's deploy script

Picked by Claude on Denton's direction (sprint 5 planning, 2026-12-07). Builds on ADR 0018 (migrations run inside the shop at start) and ADR 0040 (hosted mode, one replica).

## Context

One script, in Drizzle's repo, deploys all three apps to the one VM. It needs Shop3's side as files it can consume without knowing the shop's internals: what to run, what to set and what it must not forget. Shop3 has to ship them, and has to make a forgotten step fail loudly rather than start on a development default.

## Decision

**One Kustomize base at `deploy/k8s/shop3`**, consumed by Drizzle's script, which owns the overlay, the ingress host and TLS (Traefik), the Secrets and the `shop3` database and role on the platform Postgres. The base holds a Deployment, a Service and a ConfigMap. It creates no cluster-scoped object, no Ingress, no Secret and no Job: migrations run at start (ADR 0018).

**The base refuses to run as it stands.** `SHOP3_ENV=hosted` is in the ConfigMap, and the three URLs (`SHOP3_PUBLIC_URL`, `SHOP3_ACQUIRER_URL`, `SHOP3_ACQUIRER_BROWSER_URL`) are `REPLACE_ME`, which the hosted check rejects naming the variable. The five secrets are `secretKeyRef`s to a Secret the script creates, none optional. A Go test (`test/deploy`) reads the base files, ties the placeholders to `config.Load`, and fails on a Secret value, a development value, a 64-hex string or a PEM block in the base. It needs no kubectl, so `make test` runs it; `make deploy-check` also renders the base with `kubectl kustomize`.

**Follows Drizzle's `deploy/k8s`**: namespace `drizzle` through the kustomization's `namespace:` (the Namespace object is Drizzle's), the single label `app: shop3`, `enableServiceLinks: false`, `image: shop3:latest` with `IfNotPresent` (loaded into the cluster by the script, no registry), resource requests and a memory limit (256Mi, as Compose).

**Differs from Drizzle, and why:**

- Probes are `httpGet` on 8082, not `exec /probe`: Shop3's image is Alpine with no probe binary. Liveness and a startup probe use `/healthz`; readiness uses `/readyz`, which pings Postgres. The sprint plan named `/healthz` for both. Readiness on the database keeps traffic off a pod that cannot reach it, and liveness stays independent of it so a database restart does not restart the shop. The startup probe allows two and a half minutes, because the shop listens only after its migrations.
- The Secret is `shop3-app`, not `drizzle-app`. Drizzle's `make k8s-secrets` owns `drizzle-app` and rewrites it from its own env file, so Shop3's keys there would be lost or overwritten. A separate Secret keeps each app's rotation its own.
- The pod sets `runAsUser: 10001` (the Dockerfile's `shop3` user is named, and the kubelet cannot check a name against `runAsNonRoot`), `readOnlyRootFilesystem`, all capabilities dropped, no privilege escalation and the default seccomp profile. The binary writes no files, so there is no `/tmp` volume; if a future change writes one, add an `emptyDir`.
- The database is `shop3`, owned by role `shop3` with its own password. Drizzle's pattern is one role per service, created by init scripts that run only when the volume is first made, so a running Postgres needs the role created another way. Drizzle's plan owns that; this ADR only names the database and role.

**`make image`** builds the existing Dockerfile and tags `shop3:<git short SHA>` and `shop3:latest`, with no push. The README in `deploy/k8s/shop3` lists what the script supplies: the image, the Secret keys, the database, the URLs each overlay sets, the origin network-sim's allow-list needs (that of `SHOP3_PUBLIC_URL`), the one-replica limit and the health paths. No chain variable is in the base, so the NFT purchase route is off.

## Considered Options

- **Helm.** Rejected: a new tool, and Drizzle's manifests are Kustomize.
- **Shop3 owning its own Postgres in its base.** Rejected: a second database server on one VM, and the platform already has one.
- **Shop3's own deploy script.** Rejected: Drizzle's script deploys all three apps, so two paths would drift.
- **A `configMapGenerator`.** Rejected for now: a hashed name rolls the pod on change, but the overlay and the offline test would then have to follow the generator. The README says to restart after a ConfigMap change.
- **Placeholders that are valid https URLs.** Rejected: a forgotten overlay would start a shop pointing at a made-up host.

## Consequences

- Drizzle's deploy task reads `deploy/k8s/shop3/README.md` and creates the `shop3-app` Secret, the database and role, the overlay patch with the three URLs, the ingress and the network-sim allow-list entry.
- The acquirer URL must be https, so network-sim's in-cluster `http://` address cannot be used as is; the script supplies an https address (the README says so).
- A change to the shop's hosted settings changes the ConfigMap, the README and the Go test together.
- `make image` and `make deploy-check` are the lead's checks; the first needs Docker, the second `kubectl`, which the local guard hook denies except for a k3d context.

## Revisit when

- The shop runs more than one replica, or needs the chain: the base gains a chain block and a Secret key for the wallet.
- Drizzle moves its manifests off Kustomize.
