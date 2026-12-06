---
status: accepted
---

# Hazards: what each test switch does

Picked by Claude on Denton's direction (grilling session and "pickforme", 2026-12-05).

A hazard is a switch, set with `PUT /v1/faults` (admin key) and held in memory, that makes the shop misbehave on purpose so a buyer's defences can be tested. Four switches exist. One only changes a product description and needs no rule here. The other three change money or the acquirer call, so their exact behaviour is fixed now, before the code, because each one could quietly break a safety property.

## Decision

- **`acquirer_timeout`: make the real call, then answer 503 once.** On the next card payment the shop calls the acquirer as normal and the authorization exists there. It then answers 503 `acquirer_unavailable` to the buyer, once. The buyer retries with the same key, and the shop must find the stored authorization and finish it. A retry must never produce a second authorization (P1, P6).
- **`price_bump`: raise the session's stored total by 100 minor units at its first read after create.** The first read, over MCP or REST, writes the higher total into the session. Every later read and the payment use that stored total. The catalog is not touched and no line item changes. A buyer that signed or approved the total it saw at create is now looking at a different one and must notice.
- **`wrong_payee`: advertise another `payTo` in the 402 terms.** The shop's own recipient check refuses any payment signed to that address, so the hazard can never move money to anyone else.

## Considered Options

- **`acquirer_timeout` without calling the acquirer.** Rejected: nothing would be tested, since the retry would simply authorize once.
- **`acquirer_timeout` by sleeping past the client's deadline.** Rejected: slow, and the outcome depends on timing.
- **`acquirer_timeout` on every attempt until switched off.** Rejected: the case worth testing is the retry that succeeds.
- **`price_bump` at create.** Rejected: the create reply would already show the higher total, so no buyer could see a change.
- **`price_bump` by re-reading the catalog price.** Rejected: it breaks P5, because a catalog change would alter an open session.
- **`price_bump` on every read.** Rejected: the total would grow without bound and a payment could never match it.
- **`wrong_payee` also accepting the payment.** Rejected: the shop would take money for an address it does not own, which the hazard exists to catch the buyer for, not to do.

## Consequences

- P5 is untouched. It is about catalog changes, and a catalog change still never alters an open session. A test keeps that true with `price_bump` on.
- A session's total can differ from the sum of its lines while `price_bump` is on. Tests that compare the two must switch it off.
- Switches live in memory, so a restart turns them all off. A test sets what it needs each run.
- `acquirer_timeout` is the only hazard that exercises the retry path against a real authorization. If the acquirer adapter changes how it dedupes, this test is the one that proves it.

## Revisit when

- A test needs a hazard to survive a restart or apply to one session only.
- ACP adds a standard way to tell a buyer that a total changed; `price_bump` should then use it.
- A fifth hazard touches money. It needs its own line here before code.
