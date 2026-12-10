---
status: accepted
---

# The front page lists recent orders anonymously

Decided by Denton, 2026-12-10: "don't include recent orders on Shop3, unless it's anonymized". Closes the privacy follow-up in ADR 0050's consequences.

## Context

The front page's live list of recent orders linked every order by its ID. Since ADR 0050 an order's page shows its buyer's name and shipping address, so anyone who opened the front page could follow the links and read the addresses of recent goods orders. An order ID is a long random value, so its page is only reachable by someone who already has the ID: the buyer, from the checkout reply or the Bag. The front page was the leak.

## Decision

The list stays, but anonymous: each row shows kind, status, total and creation time. It shows no order ID and no link. The order page itself is unchanged and still shows "Ship to" to whoever holds its URL.

## Considered Options

- **Remove the list.** Rejected: the live list is how a visitor sees the shop working, and Denton allowed it when anonymous.
- **Keep the links; show the address only to the page session that paid.** Rejected: the order ID would still be public, and an agent's order has no page session, so its buyer would never see the address.
- **Anonymous rows** (chosen): the smallest change that removes the path from the front page to an address.

## Consequences

- A visitor can no longer click through from the front page to an order. A buyer reaches their order from the checkout reply or the Bag's confirmation, as before.
- Tests tell rows apart by creation time instead of order ID.
