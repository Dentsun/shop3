# Acceptance criteria

v1 is done when every scenario below passes as an automated end-to-end test. Each change runs B1 to B4 locally through `make test-e2e` (B4 also needs Node and the local Chromium; see ADR 0039). Release CI runs the same suite on pull requests into `main`, after installing the pinned Chromium (ADR 0042). B5 runs against Drizzle and Pour when `SHOP3_CROSS_APP=1` is set. S3-1 needs Drizzle and Pour, so it runs by hand before a release. Scenarios that use the shop together with Allowance live in Allowance's `docs/acceptance.md`. These IDs are public (ADR 0005), so issues and test names can cite them. They are local to this repository (ADR 0044): Allowance's B4 and B5 are other scenarios, so cite these as "Shop3 B4" elsewhere. Never weaken a P test.

## Scenarios

| # | Scenario | Passes when |
| --- | --- | --- |
| B1 | Any MCP client searches the catalog and creates a checkout | The session has the items, the total, the merchant and the accepted methods, and reads back the same over REST |
| B2 | A test card pays for goods through the mock acquirer; a declining test card tries too; the good payment is sent twice and twenty times at once | One order for the good card; the other is refused with its code and the session stays open; repeats make one order |
| B3 | A plain x402 wallet buys an NFT with no gateway | A 402 comes first; after payment the USDC is in the shop's wallet and the NFT is at the buyer's address; the same payment sent again returns the stored receipt; sent for another product it is refused |
| S3-1 | A card checkout through `network-sim` | Drizzle authorizes the token through `network-sim` (needs Drizzle and Pour's acquirer API). The clearing half, the shop's capture appearing in Pour's clearing file, is added when Drizzle and Pour's clearing exists, like Allowance's B14 |
| B4 | A person buys from the Bag page with a test card | The bag takes a shipping address before the card form shows; the browser sends the card to the acquirer, the shop receives only the token, and the order is approved and shows where it ships; a declined card keeps the bag and the session open |
| B5 | The cross-app purchase: sign-up on Drizzle, a card, a bag on Shop3, approval, close-day | The hold shows on the card's account in Drizzle; close-day clears and settles the capture once, and a second close-day posts nothing. Runs only with `SHOP3_CROSS_APP=1` |

### Status of the browser scenarios

| # | Status | Test | Run with |
| --- | --- | --- | --- |
| B4 | passes | `test/ui/tests/local/bag.spec.ts`: "two products in, one out, paid by card", "a decline, then another card from the same page" and "only the acquirer sees the card, and the inputs are empty once Pay is clicked" and "a refused country, then a good one"; `TestP4_LogScan_CoversBagFlow` reads the shop's logs after the same flow | `make test-e2e` (or `make up`, then `make test-ui`) |
| B5 | passes | `test/ui/tests/cross-app/journey.spec.ts`: "journey: sign-up, card shown once, bag, approval, hold on the dashboard, close-day clears and settles" and "journey: no request from the Bag page to the shop carries the card number"; `TestP4_CrossAppRun_ShopLogsHoldNoIssuedCard` scans the shop's logs for the issued card | `make test-cross-app`, by hand, against a Drizzle stack and a shop on `network-sim` |

B5 skips itself unless `SHOP3_CROSS_APP=1`, so `make test-e2e` does not run it; "passes" means it passes when run that way. The hosted URL and the demo video are not in this repository.

## Safety properties

Each has a test that runs on every change and in release CI.

| # | Property | Test |
| --- | --- | --- |
| P1 | Paying one session many times, at once or in sequence, makes one order and at most one approved authorization | Twenty concurrent completions; a decline, then a retry with a new token |
| P2 | One signed payment mints one token | Twenty concurrent copies of one payment; the contract refuses a reused payment ID |
| P3 | The shop's own API and the Bag page's requests never accept a card number, and nothing stores one outside the acquirer (the mock included) | API contract test; schema check; Bag page request tests (`TestBagPay_RejectsCardFields`, `TestBagPage_CardInputsHaveNoName`) and the browser check that no request carries a card number |
| P4 | A payment token, a signed payment, a key, a page session cookie or its signing key never appears in a log line | Log scan over the end-to-end run, which covers the Bag page flow (`TestP4_LogScan_CoversBagFlow`) |
| P5 | A catalog change never alters an open session or a past order | Integration test |
| P6 | A crash after settlement and before the mint, or after authorization and before the order is stored, finishes on restart without charging or minting twice | Crash tests |
