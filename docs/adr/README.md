# Architecture decisions

Read this index first, then open only the ADRs your task depends on. Every ADR here is accepted. Six are partly superseded, and each says which parts: 0006 by 0046 (its trigger), 0029 by 0036 and 0037, 0016, 0019 and 0024 by 0049 (the `stamp-NN` slug and the catalog's contents), and 0013 by 0050 (buyer and address are taken, not ignored). Numbers are local to this repo: drizzle-and-pour and allowance have their own ADRs with the same numbers and different meanings, so cite as "shop3 ADR 0010" outside this repo.

Some ADRs name working files that are not in this repository: the design spec, `docs/plan.md`, `docs/deps.md`, `docs/environment.md`, `docs/decisions-pending.md` and `CLAUDE.md`. They are local files (ADRs 0002 and 0003), and each ADR stands without them.

## Repo and project rules

- 0001 Apache-2.0 licence
- 0002 The design spec stays private
- 0003 Git hooks and agent setup stay local
- 0004 Public repository, governance files first
- 0005 Acceptance scenario and safety property IDs are public (amended by 0044)
- 0044 Acceptance scenario IDs are local to the repository
- 0006 CI runs only on release pull requests (trigger superseded by 0046)
- 0046 CI runs a fast job on pull requests into `dev` (supersedes the trigger of 0006)
- 0027 Search before writing a helper, and mark generated code
- 0035 Agent loop speed: Docker once per stream, no minor-only fix cycles, opt-in task briefs (drizzle ADR 0068)
- 0054 The README is a product page; the reference material lives in `docs/reference.md` and `docs/development.md`

## Build, services and contracts

- 0007 The card authorization key is the session plus its payment attempt
- 0008 The card network scenario passes in two halves
- 0009 Foundry runs from a pinned image; templ is pinned in `./bin`
- 0010 Local ports that do not collide with the other two repos
- 0011 A by-hand Base Sepolia smoke test
- 0012 Go libraries, tools and container images
- 0013 Checkout sessions follow the Agentic Commerce Protocol, version 2026-04-17
- 0014 The acquirer interface and the built-in mock
- 0015 The MCP server and the merchant descriptor
- 0016 Contracts: MockUSDC, ShopNFT and the deploy step
- 0017 x402 version 2, the exact scheme: the 402 and the verification
- 0018 Migrations run inside the shop at start
- 0019 Catalog seed file and the products API
- 0020 REST code from `openapi.yaml`, with oapi-codegen runtime v1.8.0
- 0021 Idempotency keys
- 0022 Checkout session storage and expiry
- 0023 Complete, the payment intent and the reconciler
- 0030 The `network-sim` adapter's done-when, and capped reconciler retries
- 0032 Refunds: the refunding intent, one money call, and how retries are counted
- 0034 The `network-sim` adapter is the existing HTTP client, and the contract suite gets a live mode
- 0043 The acquirer contract copy is re-synced with Drizzle and Pour's (amends 0014)
- 0048 A busy pool answers 503 `busy`
- 0050 A buyer and a shipping address on the checkout session; goods wait for an address (amends 0013)
- 0051 Merchant payouts: a shipped order is settled once the acquirer's payout for its capture is confirmed

## Chain and contracts

- 0024 Settle, mint and the reconciler
- 0025 The sample buyer, `make demo` and the log scan
- 0026 The Base Sepolia smoke script, and bounded log lookups
- 0047 Chain limits: a gas cap, an idle wallet, a mint retry cap and a bounded shutdown (closes gaps left open by 0026)
- 0028 Hazards: what each test switch does
- 0031 Hazards: the switches API and how they are wired
- 0033 The page sits in front of the router, and the checkout contract test shares the rig's validator

## Pages and design

- 0029 The page: templ and htmx, bare bones, polling every 2 seconds (partly superseded by 0036 and 0037)
- 0036 The shared design system and the new front end (supersedes the front-page parts of 0029)
- 0049 The catalog and its product pictures come from one product sheet (replaces the catalog of 0019 and the `stamp-NN` slug of 0016 and 0024)
- 0052 The design refresh: flat shop theme, one control height, solid and outlined buttons; the front page keeps its art (amends 0036)
- 0053 The front page lists recent orders anonymously: no order ID, no link
- 0055 The product pictures are re-cut from a sharper sheet (amends the resolution consequence of 0049)

## Bag and browser payment

- 0037 The bag, the page session and CSRF (supersedes the read-only rule of 0029)
- 0038 Card entry on the Bag page: the browser tokenizes at the acquirer
- 0039 Playwright for the shop's UI tests
- 0042 CI installs the pinned Playwright browser (settles the CI question left open in 0039)

## Hosted mode and deploy

- 0040 Hosted mode, rate limits and the purge
- 0041 The deploy contract for Drizzle's deploy script
- 0045 Hosted NFT sales and the daily mint limits

## Adding one

Take the next free number, copy the shape of the nearest existing ADR (context, options considered, decision, consequences), and add a line to the matching group above in the same change.
