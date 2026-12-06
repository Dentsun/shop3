---
status: accepted
---

# The page sits in front of the router, and the checkout contract test shares the rig's validator

Picked by the implementer of sprint 2 task S3.4 (2026-12-06), because the task left the mount and the test's home open. ADR 0029 fixed what the page is; this one fixes where it mounts and how the published contract is checked.

## Context

`api.NewRouter` takes eight positional arguments and has about 25 callers, in `main`, the buyer's and MCP's integration tests, the contract rig and a dozen `internal/api` tests. The page needs `GET /` and `GET /static/...` in front of the same server. The checkout contract (`internal/api/openapi.yaml`) was checked by the generated server code compiling against it and by a schema walk for card fields (P3), but no test held a real reply to it. The acquirer rig in `test/contracts` already validates requests and replies with `kin-openapi`.

## Decision

- **Mount.** `internal/web.New(Deps{API, Catalog, DB})` returns a handler that answers `GET` and `HEAD` for `/` and `/static/` and hands every other request to the router it wraps, untouched. `NewRouter` keeps its signature and `main` wraps its result. The dispatch is a plain `switch`, not a `ServeMux`, so no API path is cleaned, redirected or matched differently than before.
- **Reads.** The page reads the catalog through the same `Search` the REST route uses (so it sees the hazard wrapper's output) and the orders through `ListRecentOrders`, which names its columns, so the rows the page renders hold no `deliver_to`, approval code, lifecycle or capture IDs, or session ID.
- **Contract test.** `TestContract_CheckoutResponsesMatchOpenAPI` is in `test/contracts` beside the acquirer rig. The validation core of `rig.exchange` became one function, `serveChecked`, that both use. A client built on kin-openapi's `legacy` router (no new dependency) finds each route and its path parameters, sends every request through `serveChecked`, and records which `METHOD path status` it saw; the test fails unless a fixed list of those was reached (201, 200, 400, 401, 404, 405, 409, 422 and 503 across the five operations). It does not reach the 500s the contract lists, or every status on every operation, such as 401 on a GET. A 400 for a missing `API-Version` is a request the contract forbids, so that one skips the request check and still validates the reply. The wiring of the shop stack (mock in process, hazards, orders service) is one helper, `newShopStack`, which the P3 test uses too.
- **IDs.** One `ids.New(prefix)` replaces the three copies of the UUIDv7 helper (ADR 0027).

## Considered Options

- **A ninth `NewRouter` argument for the page.** Rejected: about 25 call sites change for a route no test of theirs touches.
- **`http.ServeMux` in front, as Allowance's page does.** Rejected: it redirects unclean paths and matches by its own rules, which would change how the API sees requests. Allowance's page owns almost every route; the shop's owns two.
- **Mounting the page on the `Orders` or `Merchant` handler.** Rejected: neither is about a page, and both are nil-able routes.
- **A separate fragment route for the polling list.** Rejected for one route: the page asks for `/` and swaps only `#orders`, at the cost of one catalog query per poll.
- **Putting the contract test in `internal/api` on `newPayShop`.** Rejected: a `_test.go` helper can only be shared inside its package, and ADR 0027 says to share the rig's validator, not copy it.
- **`gorillamux` for route matching.** Rejected: it pulls in `gorilla/mux`. The `legacy` router is in the module already.

## Consequences

- The router's tracing middleware wraps only the router, so a request for the page or `/static/` is not traced. They are read-only and carry no trace context worth following.
- A change to a checkout reply that leaves `openapi.yaml` behind now fails `make test-int`.
- Each order ID the page lists opens the unauthenticated `GET /v1/orders/{id}`, which returns `deliver_to` and `checkout_session_id`. That is acceptable only on a local or demo network, as ADR 0029 already says.
- The page has two queries per poll and per open tab. That is fine for a demo (ADR 0029 says so for access too).

## Revisit when

- The page grows a second route or a write action: give it a router of its own then.
- A route outside checkout needs the same check: the client takes any path in the document, so only a second document and test are needed.
