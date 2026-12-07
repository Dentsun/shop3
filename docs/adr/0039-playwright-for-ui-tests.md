---
status: accepted
---

# Playwright for the shop's UI tests

Picked by Claude on Denton's direction (sprint 4 planning, 2026-12-07). Denton approved Playwright and runs its tests in VS Code.

## Context

The shop's pages now carry a form, a card script and a page session (ADR 0037 and ADR 0038). The Go tests see the handlers, not what a browser does with the content security policy, the layout, or the requests a page makes. The UI tests need a real browser.

## Decision

- `@playwright/test` 1.65.2, pinned exactly, in `test/ui/` with a committed lockfile. These are tests only: the shop binary and its Dockerfile do not change.
- The browser is the Chromium already installed for this Playwright version on the machine. No test run downloads a browser, and `npx playwright install` is never run.
- Scope: the shop's pages, the Bag page, and the cross-app purchase journey, which lives here because the shop owns the purchase.
- `make test-ui` runs the suite. `make test-e2e` runs it before the Go end-to-end package, so the log scan also sees the browser run.
- Headed runs work in VS Code through the Playwright extension.

## Considered Options

- **chromedp in Go.** No Node toolchain. Rejected: Denton approved Playwright, and he runs it in VS Code.
- **A Go binding of Playwright.** Rejected: the Playwright project does not maintain it, and the Node package is the one its documentation covers.

## Consequences

- The repo gains a Node toolchain. ADR 0029 rejected a Node toolchain for the page. That rule still holds for the shop's app, because this toolchain serves the tests only.
- `make test-e2e` now needs Node and a Chromium for Playwright 1.65.2. Release CI runs `make test-e2e` (ADR 0006), so CI needs the same browser. How CI gets one is not decided here; the no-download rule is for the local machine.
- `node_modules`, test results and reports are ignored by git.

## Revisit when

- Release CI cannot get a browser without a download. The CI step then needs its own decision, such as a cached browser or a smaller suite there.
- Playwright's pin moves. A new version is a new pin, with its line in `docs/deps.md`.
