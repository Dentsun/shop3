---
status: accepted
---

# The sample buyer, `make demo` and the log scan

Picked by Claude on Denton's delegation (dependencies and small choices delegated, 2026-12-05).

Scenarios B2 and B3 and property P4 need a client that drives the running shop, and the demo needs the same client with a person watching. The shop already had a raw MCP test (B1) and a hand-signed x402 test, so the question was what the client is and how P4 is scanned.

## Decision

- **The buyer is a Go package, `examples/buyer/buyer`, with a thin `examples/buyer/main.go` on top.** The end-to-end tests call the package, `make demo` runs the command, and it adds no module and no dependency: the MCP SDK, `go-ethereum` and `google/uuid` are already imported by the shop.
- **Its non-test code imports nothing from the shop's own packages.** It decodes the 402 and the sessions with its own types and signs EIP-3009 with `go-ethereum`'s `apitypes` EIP-712 encoder, while the shop verifies with a hand-written digest. Its tests use the shop's verifier on purpose: one checks the two agree, and B3 checks it again on Anvil. That is what "any x402 client can buy" means here.
- **It is careful with what it signs.** It refuses an offer whose chain, token or payee differs from the shop's published descriptor, or whose amount is not the catalog price, or whose signing window is outside 1 to 600 seconds, and it asks the payment provider for a token that allows exactly the session total. It knows the `mock` provider and refuses any other name (`network-sim` arrives with the Drizzle tasks).
- **The buyer gets its card token from the provider itself** (`/mock-acquirer/v1/acquirer/payment_tokens`), never through the shop, so the card number never reaches the shop.
- **`make demo` is `make up` plus the buyer, and leaves the stack running** so the two orders can be read; `make down` ends it. The buyer funds a fresh wallet with MockUSDC through Anvil's unlocked first account (`-faucet-rpc`, off by default, development chains only). `BUYER_WALLET_KEY` pays from an existing funded wallet instead, which a testnet run needs.
- **P4 is scanned by the last end-to-end test, over the Compose logs of the run.** Each test registers the secrets it used (payment tokens, signed headers and their signatures, the buyer wallet's key); the scan adds the shop's fixed development keys and the test card numbers, reads `docker compose logs` of the shop, Postgres and the deploy step, and fails if any appears, naming what leaked rather than printing the value (a docker error prints only its error and the size of the output). It fails too when it cannot see the shop's log or when the payment tests did not run, so it cannot pass by looking at nothing. With an external token (`SHOP3_TOKEN_ADDRESS`) the x402 tests skip, so it requires payment tokens only and not signatures. It runs only under `make test-e2e`, which sets `SHOP3_E2E_COMPOSE_PROJECT`.

## Options considered

- **The buyer as a `main` package only, with the tests running it as a subprocess.** Fewer files, but the tests would parse its output and could not hold a signed payment to send twice, as B3 needs. Rejected.
- **The buyer reusing `internal/x402` and `x402test` to sign.** Less code, but a shared mistake in the digest would pass every test. Rejected.
- **A log scan as a shell step in the Makefile.** It would not know the random tokens and signatures a run produced, only the fixed keys. Rejected.
- **A scan in `TestMain`.** Runs last whatever the order, but is invisible in `go test -v`. Rejected for a named test in a file that sorts last.

## Consequences

- A change to the shop's wire formats that the buyer does not follow fails B2, B3 or the demo, which is the point.
- Anvil's log is not scanned: it prints its own published development keys, the shop wallet's among them, at every start.
- When a `make test-e2e` run fails, the Makefile dumps the logs of Postgres and the deploy step only, not the shop's, because the shop's log is where a leak found by P4 would be.
- The scan covers the strings the tests know. A secret the tests never generate cannot be found by it.
- The sample buyer does not exercise the hazards (a 402 with another payee, a rising total) beyond refusing a wrong payee and signing only the session total; the hazard switches arrive in a later task.
