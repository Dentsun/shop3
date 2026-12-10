---
status: accepted
---

# Merchant payouts: a shipped order is settled once the acquirer's payout for its capture is confirmed

Decided by Denton, 2026-12-09 (sprint 8 approval: the shop's reconciler reads the acquirer's payouts and shows each card order as paid out, with the date, the amount and the transfer). The status, the matching, the poll window and the page were picked by Claude under his delegation, 2026-12-09. Extends ADRs 0014, 0023 and 0032.

## Context

A card order ended at `shipped`: the shop captured the money and never learned whether the merchant was paid. Drizzle and Pour's `network-sim` now pays each merchant one USDC transfer per settled business day, and lists the payouts at `GET /v1/acquirer/payouts?from=&to=` with the merchant's API key (Drizzle ADR 0127). Each payout names the lifecycle IDs of the day's captures it pays for.

The contract copy (`internal/api/acquirer.openapi.yaml`) is re-synced from Drizzle's, with its contract test (ADR 0043). A payout has a status: `pending`, `sent`, `confirmed` (the transfer is ten blocks deep), `reverted`, `no_address` and `nothing_due`. Its `payout_minor` is the whole day's payout for the merchant, not one order's share: the acquirer fee, interchange and the day's other orders are inside it.

The business date is a counter in `network-sim` that every `close-day` advances by one, so on a shared development stack it can run ahead of the wall clock. A capture's reply names the business date it was queued on, and that is the date of the payout that pays for it.

## Decision

- **A new final status, `settled`.** A card order goes `paid`, `shipped`, `settled`. Migration 00013 widens `orders_status_check`, adds `capture_business_date`, `payout_date`, `payout_minor` and `payout_tx`, and checks that a settled order has the last three. Down turns `settled` back into `shipped` before it restores the old check. NFT orders never settle.
- **Only a `confirmed` payout settles.** `pending` has no hash, `sent` may still revert, and `reverted`, `no_address` and `nothing_due` mean no money moved. A payout in another currency than USD, with no amount, with a hash that is not 0x and 64 lowercase hex digits or with a date that is not YYYY-MM-DD settles nothing, and is skipped without an error. A `sent` payout is picked up on a later poll once it is confirmed.
- **One conditional update.** `SettleOrders` sets the status, the date, the amount and the hash on goods orders that are `shipped` and whose lifecycle ID the payout lists, and nothing else. So an order is settled once (a repeat poll, a later payout that names it again and concurrent polls all match zero rows), a paid, refunding or refunded order is never touched, and a lifecycle ID this shop has no order for matches nothing. Only the capture lifecycle IDs are read. Another merchant's payouts never arrive: the acquirer authenticates the key and lists only that merchant's.
- **The poll lives in the reconciler's pass** (every 5 seconds, `reconcilePayouts` in `Reconcile`). It runs only while a shipped order waits, so a shop with none asks nothing; with one waiting it makes one to four reads per pass. The range is the shipped orders' business dates: the capture's date from the reply, kept by `Ship`, or the day it shipped for an order shipped before this migration. The acquirer takes at most 31 days, so a longer range is asked for in windows, and at most four windows back from the newest date: older orders stay shipped (they were captured before the payouts existed or their payout never came).
- **An acquirer without the route is not a failure.** The mock serves an always-empty list. An older `network-sim` answers 404, which `HTTPClient.Payouts` returns as `ErrNoPayouts`; the poll logs once at info, asks again next pass, and the shop stays healthy. A 503 or a timeout is a warning and the next pass retries; any other failure is returned with the reconciler's other errors.
- **The `Acquirer` interface gets `Payouts`.** The shop's one implementer is `HTTPClient` (the mock is reached through it, in process); a GET takes no `Idempotency-Key`.
- **The order page** shows a settled order's progress as Paid, Shipped, Paid out, and a "Paid out $97.70 on 2026-12-05" section with the transfer hash as text: the shop has no explorer URL setting. The page's query adds the three payout columns and still never reads the lifecycle ID. A refunded order keeps its payout columns but shows no payout.
- **A settled order can still be refunded**, and a ship of a settled order comes back unchanged, as a ship of a shipped one does (ADR 0032). The refund calls the acquirer's refund of the capture, as for a shipped order; the money comes back out of a later payout.
- **The payout address is the shop's wallet.** Nothing new is configured in the shop. `network-sim` pays the address in `DRIZZLE_NETWORK_SIM_MERCHANT_PAYOUTS` (default `SHOP30000000001=` the shop's default wallet, `SHOP3_WALLET_ADDRESS`); the README and the cluster notes name the variable, because the shop's own Compose does not start `network-sim`.

## Considered Options

- **Settle on `sent`.** Rejected: a reverted transfer would leave an order shown as paid out with nothing behind it.
- **Poll the last 30 days from today.** Rejected: the business date can run ahead of the wall clock on a stack that closes days by hand, so the payout could sit outside the range.
- **Store the payout in its own table.** Rejected: one payout covers many orders, but the page needs one line and one hash per order; three columns on the order are the smallest record, and the payout stays at the acquirer.
- **Show the order's own share.** Rejected: the shop cannot compute it. The fee and interchange are per day, so the page shows the payout as the acquirer reports it.
- **Link the hash.** Rejected for now: no explorer URL exists in the configuration, and a local Anvil has none.

## Consequences

- The "Paid out" amount is the whole day's payout, and the order page is public by order ID (ADR 0050 notes the front page links every recent order). A visitor can therefore read a day's payout total of the demo merchant from any settled order. The data is testnet and made up; if the shop ever shows real money, show the order's own total here instead, or nothing.
- An order shipped more than four windows (124 days) before the newest shipped order stays shipped. A merchant with no payout address, or a shop on an acquirer that never pays (the mock, or `network-sim` with payouts off, as the hosted Compose leaves them), keeps its orders `shipped` for good.
- The poll asks the acquirer for one to four windows every 5 seconds while any order is shipped. On the mock that is in-process calls. On `network-sim` with payouts off (the hosted Compose and the cluster), orders never settle, so the reads continue for as long as one shipped order exists; each is a cheap indexed read, and turning the poll off for that case needs a setting the shop does not have yet.
- A settled order's page does not refresh itself; a reload shows it once the poll has run. The cross-app journey reloads the page until it reads "Paid out".
- Allowance and any client that reads `status` from `GET /v1/orders/{id}` can now see `settled`; the OpenAPI file gives `status` as a plain string, and no known client matches on `shipped` alone.
- Tests: `TestClient_Payouts*`, `TestMock_PayoutsAreAnEmptyListInsideTheContract`, `TestReconcile_*` (two payouts, a repeat poll, an unknown lifecycle, another merchant's lifecycle, the statuses that do not settle, concurrent polls, the windows, a missing route, an outage), `TestShip_*Settled*`, `TestRefund_ASettledOrder*`, `TestSettledOrders_Integration_*`, `TestOrderView_SettledShowsThePayout`, `TestOrderPage_ShowsThePayoutOfASettledOrder`, and the cross-app journey's last step.

## Revisit when

- The shop shows real money or an explorer exists: link the hash, and show the order's own total.
- A merchant needs payouts from before the window: raise the cap or read the range from the oldest unsettled order.
- Payouts can be `pending` for long: settle on `sent` with a way back if one reverts.
