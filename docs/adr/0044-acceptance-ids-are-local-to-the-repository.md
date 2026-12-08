---
status: accepted
---

# Acceptance scenario IDs are local to the repository

Picked by Claude under Denton's delegation (2026-12-07). Amends [ADR 0005](0005-acceptance-ids-are-public.md): its ownership line and its rule that a `B` ID names one scenario across Shop3 and Allowance.

## Context

ADR 0005 gave this repository scenarios B1 to B3 and S3-1, gave Allowance B4 to B21, and said a `B` ID names one scenario across both. The Bag page and the cross-app journey were later added to `docs/acceptance.md` here as B4 and B5, and a test pins those rows. Allowance's B4 and B5 are different scenarios, so the same ID now names two things.

## Considered Options

- **`B` IDs are local to each repository (chosen).** This is already how ADR numbers and `P` IDs work. Nothing is renamed.
- **Rename this repository's B4 and B5 to IDs nobody else uses.** Every ID would be unique, but the rows are pinned by a test and cited in the README's demo script, and the gain is small while each repository reads its own `docs/acceptance.md`.

## Decision

- A `B`, `S` or `P` ID is defined by the `docs/acceptance.md` of the repository that cites it. This repository owns B1 to B5 and S3-1.
- Outside this repository, cite a scenario with the repository's name: "Shop3 B4".

## Consequences

- Shop3 B4 and B5 are not Allowance's B4 and B5. A document that speaks about both repositories must say which it means.
- A rename to unique IDs stays possible later; it would touch `docs/acceptance.md`, the README and the docs test.
