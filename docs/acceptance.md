# Acceptance criteria

v1 is done when every scenario below passes as an automated end-to-end test. Every task runs B1 to B3 locally through `make test-e2e`, with nothing else installed; release CI runs the same suite on pull requests into `main`. S3-1 needs Drizzle and Pour, so it runs in Allowance's `make smoke`, by hand before a release. The scenarios that use the shop together with Allowance and Drizzle and Pour live in Allowance's `docs/acceptance.md`. These IDs are public (ADR 0005), so issues and test names can cite them. Never weaken a P test.

## Scenarios

| # | Scenario | Passes when | Epic |
| --- | --- | --- | --- |
| B1 | Any MCP client searches the catalog and creates a checkout | The session has the items, the total, the merchant and the accepted methods, and reads back the same over REST | S1 |
| B2 | A test card pays for goods through the mock acquirer; a declining test card tries too; the good payment is sent twice and twenty times at once | One order for the good card; the other is refused with its code and the session stays open; repeats make one order | S1 |
| B3 | A plain x402 wallet buys an NFT with no gateway | A 402 comes first; after payment the USDC is in the shop's wallet and the NFT is at the buyer's address; the same payment sent again returns the stored receipt; sent for another product it is refused | S2 |
| S3-1 | A card checkout through `network-sim` | Drizzle authorizes the token through `network-sim` (needs Drizzle and Pour's acquirer API). The clearing half, the shop's capture appearing in Pour's clearing file, is added when Drizzle and Pour's clearing milestone exists, like Allowance's B14 | S3 |

## Safety properties

Each has a test that runs in every task and in release CI.

| # | Property | Test |
| --- | --- | --- |
| P1 | Paying one session many times, at once or in sequence, makes one order and at most one approved authorization | Twenty concurrent completions; a decline, then a retry with a new token |
| P2 | One signed payment mints one token | Twenty concurrent copies of one payment; the contract refuses a reused payment ID |
| P3 | The shop's own API never accepts a card number, and nothing stores one outside the mock acquirer | API contract test; schema check |
| P4 | A payment token, a signed payment or a key never appears in a log line | Log scan over the end-to-end run |
| P5 | A catalog change never alters an open session or a past order | Integration test |
| P6 | A crash after settlement and before the mint, or after authorization and before the order is stored, finishes on restart without charging or minting twice | Crash tests |
