# Rules for coding agents

These rules apply to every change, by a person or an agent.

1. The design spec is kept outside this repository (ADR 0002). The rules below, the ADRs and the component READMEs are its public record: if the code must differ from them, update them in the same pull request and say why.
2. Regression rule: when you hit a bug, first write a test that fails because of it, then fix it, then keep the test. The pull request names that test.
3. Never weaken, skip or delete a safety test (one order per session, one token per payment, no card numbers stored) to make a change pass.
4. One build task per pull request. A task is done when `make lint`, `make test`, `make test-int` and `make test-e2e` pass locally and the component README is current. CI runs the fast job (generated, lint, unit tests) on pull requests into `dev` and `main`, and the Docker suites only on release pull requests into `main` and on dispatch (ADR 0046), so the local run is still the full check.
5. Every new mutating endpoint ships with a duplicate-request test and a concurrent-request test.
6. No new dependency or container without an ADR in `docs/adr/`.
7. Before writing a helper, test harness or fake, search the repo for one. A second copy goes into a shared package with the differences as parameters; never copy another package's helper.

## Safety properties

Each holds at all times and has a test. [`docs/acceptance.md`](docs/acceptance.md) lists them with their `P` IDs, beside the acceptance scenarios (ADR 0005).

- Paying a checkout session twice makes one order, even under concurrent requests.
- One signed x402 payment buys one NFT and mints one token, even if it is sent many times.
- A card number is never accepted by the shop's own API and never stored.
- A payment token, a signed payment or a key is never logged.
- A later catalog change never alters an open session or a past order.

## Boundaries

- Goods are priced in USD cents (`int64`, fields end in `_minor`). NFTs are priced in USDC base units (`int64`, six decimals, fields end in `_base`). The shop never converts one to the other. No floats.
- Outside effects follow intent before effect: record what is about to happen, then call the acquirer or the chain, with a key the other side can dedupe on.
