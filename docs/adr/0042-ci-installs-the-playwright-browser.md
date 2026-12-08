---
status: accepted
---

# CI installs the pinned Playwright browser

Picked by Claude under Denton's delegation (2026-12-07), when the sprint 4 release PR's `e2e` job failed: no browser on the runner. This settles the question that ADR 0039 left open.

## Context

`make test-e2e` runs the UI tests before the Go end-to-end package (ADR 0039), and release CI runs `make test-e2e` (ADR 0006). The GitHub runner has no Chromium for Playwright 1.65.2, so every UI test failed at browser launch. ADR 0039's no-download rule is for the local machine, and it said that CI needs its own decision.

## Decision

- `make test-ui` runs `npx playwright install --with-deps chromium` in `test/ui/` when the `CI` variable is set (GitHub Actions sets `CI=true`), after `npm ci` and before the tests. The browser build comes from the pinned `@playwright/test` version, so it always matches the tests. The step lives in the Makefile, not in the workflow file, so CI and a local run share one recipe.
- Local runs, with `CI` unset, keep ADR 0039's rule: they use the Chromium already installed, and the Makefile never downloads one.

## Considered Options

- **Cache the browser between CI runs.** It saves about a minute per run, but it adds a cache key and a restore step that can go stale. Rejected for now.
- **Leave the UI tests out of CI.** Rejected: the release would ship pages that no browser has checked.

## Consequences

- Each CI `e2e` run downloads Chromium and its system packages: about a minute, and no secret.
- Moving the pin changes the browser that CI installs. No CI edit is needed.
