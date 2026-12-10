---
status: accepted
---

# The README is a product page; the reference material lives in docs/

Decided by Denton, 2026-12-10: the README should present Shop3 the way a polished open-source tool does, and the reference material should move out of it.

## Context

The README had grown to 551 lines. It opened with a short description, then held the demo script, the checkout and order API, the MCP tools, the pages, the acquirers, NFTs over x402, the test switches, the configuration table, hosted mode and the test commands. A visitor had to read past all of it to learn what Shop3 is and how to run it. The docs test checked the README alone for make targets that exist, spec IDs and the demo script.

## Decision

The README is a product page: a tagline, a testnet-only notice, what it is, what it can do today, how it works in three diagrams, a quick start, the three-project table, links to the documentation and the licence. The rest moves, without being cut, into two files:

- `docs/reference.md`: the checkout flow in detail, the catalog, checkout sessions, paying and orders, the MCP tools and the merchant descriptor, the pages and the bag, the acquirers, NFTs over x402 and the configuration table.
- `docs/development.md`: the demo script, the live check against network-sim, the test switches, the sample buyer, the contracts, hosted mode, the tests and tools, and how the three repos connect.

The docs test now checks all three files for make targets that exist and for spec IDs, and reads the demo script from `docs/development.md`. Links that named README headings (the Makefile comment at `test-cross-app`, the cross-app journey's header comment, the deploy README's hosted-mode link) point at the new files.

## Considered Options

- **Move the reference to `docs/`** (chosen, Denton, 2026-12-10): the README stays short, the reference keeps every word, and each file has one job.
- **Collapsible sections in the README.** Rejected: the page stays about as long, a long README is still a long README to search, and the diagrams and the API tables would compete on one page.
- **Trim the reference hard.** Rejected: the reference is accurate and tests cite it. Deleting it would lose facts that nothing else records.

## Consequences

- Older ADRs say "the README" for text that is now in `docs/reference.md` or `docs/development.md` (0013, 0040, 0041, 0044). They stand as written; this ADR says where it went.
- A new section of reference material goes into `docs/`, not the README. The README's capability list changes only when what Shop3 does changes.
- A heading the docs test or another file cites (`## Demo script`, `Tests and tools`, `#hosted-mode`, `#against-network-sim`) must keep its name or the citing file changes with it.
