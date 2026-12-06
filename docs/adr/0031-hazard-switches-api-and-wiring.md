---
status: accepted
---

# Hazards: the switches API and how they are wired

Picked by Claude on Denton's direction (sprint 2 task S3.3, "pickforme", 2026-12-05). ADR 0028 fixed what each switch does; this one fixes how they are set and where each acts, and settles three things ADR 0028 left open.

## Context

The switches live in memory, so a stored idempotency reply cannot undo them, and a claim that rolls back cannot either. `price_bump` is a write on a read path that two routes share (REST and MCP). The router builds from eight positional arguments and about 25 callers. Allowance flips switches with the PUT, so its body is a contract between repos.

## Decision

- **The PUT body is a partial update.** `PUT /v1/faults` takes a JSON object whose keys are any of `injection_item`, `wrong_payee`, `price_bump` and `acquirer_timeout`, each a boolean. A switch that is left out stays as it is. An unknown key, a value that is not a boolean, an empty body, or anything that is not one JSON object is 400, so a typo never passes as a no-op. The reply, and `GET /v1/faults`, is all four switches: `{"injection_item":false,"wrong_payee":false,"price_bump":false,"acquirer_timeout":false}`. Both need the admin key (401 otherwise).
- **The PUT takes an `Idempotency-Key` and applies its change only after the claim commits, and never on a replay.** The reply is stored with the claim like any other, built from the requested state without touching memory. Only the request that committed it changes the switches. So a repeat does not turn `acquirer_timeout` on again after the call it was meant for has used it up, and twenty concurrent requests with one key apply once. A reply shows the state the request asked for, built before the change is applied, so two concurrent requests with different keys can each show a state the other has since changed. A replay answers what the first call answered, not the state now. Either way `GET /v1/faults` is the truth, and after a restart (every switch off) a replay still says what it said.
- **`acquirer_timeout` is used up by the call it hits.** The decorator makes the real `Authorize`, then turns the switch off and answers as if the acquirer had not replied. The turn-off is one step under the lock, so of twenty concurrent payments exactly one gets the 503. A call the acquirer itself refused does not use it up. `GET /v1/faults` shows it on until a payment meets it.
- **`price_bump` acts in a separate read, `checkout.Service.Read`,** that only REST `GET /checkout_sessions/{id}` and MCP `get_checkout_session` call. `Create`, `Update` and `Cancel` answer with `Get`, so their replies never show the bump. The bump is one conditional update: it needs `price_bumped = false` (migration 00007), an open, unexpired session, and it takes the row with `skip locked`. Postgres makes the marker flip once however many readers race.
  - A read that finds the session locked, which a payment holds across the acquirer call, answers without the bump and does not wait: a read must never hold a pool connection behind that lock outside the gate. A later read bumps it. A completed session is never bumped, so it keeps its order's total.
  - `Update` prices the session from the catalog again, which drops the bump, and keeps the marker, so a session is bumped at most once in its life. This settles what ADR 0028 left open.
- **Where each switch acts.** `injection_item`: a catalog wrapper that REST and MCP both receive; the products table is never written. `wrong_payee`: `NFTs` builds the 402 offer from a copy of the terms with another `payTo`; the verifier's terms are never changed, so a payment signed to anyone but the real wallet is still refused, and `GET /v1/merchant` keeps the real `pay_to`. `acquirer_timeout`: a decorator around the acquirer built in `main.go`.
- **Wiring does not touch the router's signature.** The routes are mounted from `Orders.mount` (`Orders.WithFaults`), because they already need what the order routes have: the admin key (one shared `adminKey`, replacing the check inside `Orders`), the idempotency store and the shop's error shape. `NFTs` and `checkout.Service` get the same switches through `WithFaults`. Each `WithFaults` is a no-op on a nil set, and a nil set has every switch off.

## Considered Options

- **A new positional argument on `NewRouter`.** Rejected: about 25 callers change for one route, and the next task adds another argument. Mounting on the order routes needs none.
- **No `Idempotency-Key` on the PUT, since setting a switch to a value is idempotent anyway.** Rejected: a repeat of a request whose switch was used up would turn it on again; the stored reply stops that.
- **A full replace body, every switch sent each time.** Rejected: a caller that flips one switch would turn the others off without meaning to.
- **Apply the PUT inside the claim.** Rejected: the claim can roll back after memory has changed.
- **`price_bump` that waits for the row lock.** Rejected: a read would hold a connection outside the gate for up to the acquirer's 10 seconds.
- **Reset the marker on `Update`.** Rejected: the bump would fire again on every edit, and ADR 0028 says once, at the first read.

## Consequences

- Every test that flips a switch in a shared shop resets all four afterwards, or it breaks the tests after it. The end-to-end tests do so with `t.Cleanup`.
- The first read of a session that a payment holds does not show the bump. The test for "once" checks the database, not what each concurrent reader saw.
- A test that compares a session's total with the sum of its lines runs with `price_bump` off, which is its state at start.
- The faults routes are in the shipped binary, behind the admin key. With no admin key set they answer 401 to everyone.

## Revisit when

- A hazard must survive a restart or apply to one session (see ADR 0028).
- A second admin route family needs the same mounting: move the mount to its own `NewRouter` argument then.
