# Shop3

A small online shop that sells goods for cards and NFTs for stablecoins, built so that AI agents can buy from it and so that its payment and error handling can be tested.

## Language

**Order**:
The record of one completed purchase, created when a checkout session is paid. It moves through states such as paid, shipped, settled and refunded.
_Avoid_: Purchase, transaction

**Checkout session**:
One buyer's basket and its total, open for a short time and paid at most once. Paying it makes exactly one order.
_Avoid_: Cart, basket

**Acquirer**:
The service that takes a card payment on the shop's behalf: it approves or declines the charge and later collects the money. The shop talks to it through one fixed interface; a built-in fake stands in when nothing real is running.
_Avoid_: Payment processor, gateway

**Refund**:
Giving a buyer their money back after the order has shipped.
_Avoid_: Chargeback, return

**Payout**:
The acquirer's transfer of a day's card money to the shop's wallet. When a payout is confirmed, the orders it covers become settled, and the order page shows the payout's date, amount and transfer hash. The amount is the whole day's payout, not one order's share.
_Avoid_: Settlement (that is the acquirer's step with the card issuer)

**Reversal**:
Cancelling a card approval before the money has been collected, so the buyer is never charged. Used instead of a refund when the order has not shipped.
_Avoid_: Void, cancel

**Capped retry**:
Trying a failed step again a fixed number of times, then stopping and marking it failed instead of trying forever.
_Avoid_: Backoff, retry loop

**Hazard**:
A switch that makes the shop misbehave on purpose, for example by quoting a higher price or asking to be paid to the wrong address, so that a buyer's defences can be tested.
_Avoid_: Fault, bug, chaos mode

**Bag**:
The basket a page session builds on the Bag page. It is that session's open checkout session, so its lines, prices and total come from the catalog.
_Avoid_: Cart

**Page session**:
The browser's session with the shop's pages: a random ID in the database, held in a signed cookie. It owns the bag. There is no login.
_Avoid_: Login, user session

**Card token**:
A one-time token from the acquirer that stands for a card, for one checkout session, one merchant, a maximum amount and a short time. The shop receives only this, never a card number.
