---
status: accepted
---

# The page: templ and htmx, bare bones, polling every 2 seconds

Picked by Claude on Denton's direction (grilling session, 2026-12-05).

Partly superseded by ADR 0037 (the read-only rule).

The shop gets a page at `/` so a person watching a demo can see the catalog and orders appear without reading JSON. Denton asked for pages that are bare bones and cheap. Allowance already builds its pages with `templ` and htmx (allowance ADR 0020), and Drizzle and Pour's dashboard will too, so the three repos share one page stack.

## Decision

- **Read-only.** `/` shows the catalog and the 20 most recent orders with their status. It has no forms and no login, and it shows no token, key or payer data (P4).
- **Polling.** The orders list refreshes with `hx-trigger="every 2s"`. The reconciler ticks every 5 seconds, so 2 seconds is never behind by more than a tick.
- **`templ` for templates.** `.templ` files live in `internal/web`; the generated `_templ.go` files are committed and checked by `make check-gen`, as ADR 0009 already says. `templ` escapes page text by default.
- **htmx 2.0.11, vendored.** `htmx.min.js` is copied into the repo and embedded with `go:embed`, so no page loads anything from another origin. SHA-256: `d6fdc75f204e6bdefa99b69bf1e6d4ac69b8a364f77929f45c13476b4000f717` (the same file Allowance vendors).

## Dependencies this brings

| Dependency | Version | Why |
| --- | --- | --- |
| `templ` code generator (CLI) | v0.3.1020 | Turns `.templ` into Go. Installed into `./bin` by `make tools` (the pin lives at the top of the Makefile); `make gen` runs `templ generate`. ADR 0009 chose this install route; this is the version. |
| `github.com/a-h/templ` (runtime library) | v0.3.1020 | The generated code imports it. Same version as the CLI, so they cannot drift. |
| htmx (vendored file, not a Go module) | 2.0.11 | Partial page swaps for the polling list. Licence 0BSD. |

Allowance picked v0.3.1020 because newer templ releases need Go 1.26 and the repos build on 1.25; Shop3's `go.mod` is on 1.25.4, so the same pin applies. The matching `docs/deps.md` entry is added with the code, in the task that introduces them.

## Considered Options

- **No page.** Rejected: the demo would show nothing between the buyer's output and a `curl`.
- **Go's `html/template`.** No new dependency, but templates are checked at run time and the two sibling repos would use a different stack. Rejected.
- **`<meta http-equiv="refresh">`.** Needs no JavaScript, but reloads the whole page and loses scroll position. Rejected.
- **Server-sent events or a WebSocket.** Rejected: a long-lived connection and a broadcaster for a list that changes every few seconds.
- **A single-page app.** Rejected: a Node toolchain for a read-only list.
- **htmx from a CDN.** Rejected: a third-party request on every load, and the hash would not be pinned in the repo.

## Consequences

- `make tools` gains `templ`, `make gen` gains `templ generate`, and `.gitattributes` marks `*_templ.go` as generated (ADR 0027).
- Anyone who can reach the shop can read the page, and so can see order IDs and totals. That is fine for a local demo and not for a public deployment.
- Each open page makes one small request every 2 seconds.
- A vendored file does not update itself; a new htmx version is a deliberate copy with a new hash.

## Revisit when

- The page needs a write action or a login. It then needs the CSRF and cookie rules Allowance's ADR 0020 sets, not just a copy of the markup.
- The shop is deployed beyond a local or demo network, so the order list needs an access rule.
- templ's newer releases support Go 1.25, or the module moves to Go 1.26: bump all three repos together.
