---
status: accepted
---

# Chain limits: a gas cap, an idle wallet, a mint retry cap and a bounded shutdown

Decided by Denton, 2026-12-07 (sprint 6 approval). Builds on ADR 0024 (settle, mint and the reconciler), ADR 0026 (Base Sepolia, which left four chain gaps open) and ADR 0030 (capped card retries).

## Context

On Anvil nothing in the NFT path can run away. On a public chain the shop wallet pays real gas and has one nonce sequence. ADR 0026 left open: no gas price cap, no gate against queueing behind a stuck transaction, no cap on mint retries, Circle's `Error(string)` reverts mapped to one generic code, and a reconciler that retries every payment on every tick with a shutdown that can wait forever on a hung RPC call.

The rule behind most of this: once a payment has settled on chain the customer has paid. The shop never marks such a payment `failed`.

## Decision

- **Gas cap.** `SHOP3_MAX_GAS_GWEI` (default 5). In `send`, after the suggested gas price is read, a price above the cap returns a waiting error (`ErrGasAboveCap`, not a revert) and nothing is sent. The payment waits for the reconciler and goes through when the price falls. A spike does not fail a payment by itself, but one that outlasts the authorization's validity window lets the payment expire. The first cap hit of a spike is logged at warn level with the price and the cap (once per spike, in memory, so a restart logs again), which is how a person sees why sales are waiting. The default must sit above Anvil's suggested price; if it does not, the default is raised and this ADR records the reason. Anvil's default hardfork uses EIP-1559, so its `eth_gasPrice` is the base fee plus the suggested tip: a base fee of 1 gwei at start (`INITIAL_BASE_FEE`) and a minimum tip of 1 gwei, about 2 gwei, falling on near-empty blocks (1.875 gwei, `INITIAL_GAS_PRICE`, applies only before London); the default of 5 gwei sits above it. This is Foundry's documented default and source, not a measurement taken on a running Anvil. There is no Anvil test of the cap: the tests use a fake JSON-RPC node.
- **WalletIdle gate.** In `send`, under the sequencer and before signing, if the wallet's pending nonce differs from its confirmed nonce, `send` returns a waiting error. A transaction is never queued behind a stuck one. The way out is a by-hand replacement at the same nonce, which the hosted runbook describes. The shop logs once at error level after 10 minutes of waiting. A stuck transaction therefore pauses NFT sales until a person replaces it.
- **Mint retry cap.** `deliver` counts each failed mint attempt in `payments.mint_attempts`, in its own statement outside the chain call. At 10 attempts (the card cap of ADR 0030) the payment becomes `mint_failed`, and only once `TokenOfPayment` reads zero and the wallet is idle, so a wait never counts. The order stays `paid`. `mint_failed` is final for the reconciler, and the purchase route answers 202 with that status and no receipt. The shop logs once at error level with the payment ID, never the signature. The money is kept and the stuck mint is for a person, because a refund would need a second on-chain transfer and a decision about the token.
- **Circle's reverts.** `Error(string)` (selector `0x08c379a0`) is decoded. The strings of Circle's EIP-3009 checks map to the existing codes (not yet valid, expired, invalid signature, insufficient balance); any other reason stays `invalid_transaction_state`. The strings are read from Circle's FiatToken source at the version deployed on Base Sepolia and pinned in a unit test. This also makes ADR 0024's clock-lag wait work on Circle's token, which ADR 0026 recorded as not firing.
- **Reconciler backoff.** The NFT reconciler keeps an in-memory, per-payment backoff: 5 seconds, doubling to 5 minutes, reset by a success. The request path and the card reconciler are unchanged. A restart forgets the backoff, which costs one extra try.
- **Bounded shutdown.** On a signal the reconciler context is cancelled before the HTTP server shuts down, and the process waits at most 10 seconds for the reconcilers, logging any still running. The chain client and the pool are closed only after a clean wait; otherwise the process returns without closing them, since the chain is the record (ADR 0024) and the next start recovers. This replaces two unbounded waits.

## Considered Options

- **Fail the payment above the gas cap.** Rejected: the customer has signed and the authorization is still valid, so a wait is cheaper than a failure that needs a refund path.
- **Queue behind a stuck transaction, or send a duplicate at a higher price.** Rejected: queued transactions pile up behind the stuck one, and a duplicate only burns gas. Pausing sales and replacing by hand is the safe, visible answer for a solo project.
- **Mark a payment that cannot mint `failed`, or refund it.** Rejected: the settlement happened and the money is kept, so `failed` would say otherwise. An alert with no terminal state would retry forever.
- **A persisted backoff column.** Rejected: one replica and a rare event do not justify a column.
- **Wait for the reconcilers with no bound.** Rejected: one hung RPC call would hold the process past its termination grace period.

## Consequences

- Migration: `mint_attempts integer not null default 0` on `payments`, and the status check widened with `mint_failed`.
- A stuck transaction stops all NFT sales until a person replaces it. The runbook must say how.
- A `mint_failed` payment stays `paid` with no token until a person acts, and the log line is the only signal.
- The deploy's termination grace period must cover the shutdown budget (request drain, the 10 second reconciler wait, and slack).
- A gas price that stays above the cap holds every payment pending, visible as 202 answers and a warn log, until the spike ends or an unsettled payment expires.
