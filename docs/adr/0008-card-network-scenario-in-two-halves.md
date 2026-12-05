---
status: accepted
---

# The card network scenario passes in two halves

Picked by Claude on Denton's delegation ("pickforme"), confirmed by Denton, 2026-12-04.

Scenario S3-1 runs a card checkout through Drizzle and Pour's card network simulator. In full it ends with the shop's capture appearing in Drizzle and Pour's clearing file. The acquirer API this repository needs arrives before Drizzle and Pour's clearing milestone, so the full scenario can't pass when the adapter is built.

S3-1 passes when Drizzle and Pour authorizes the payment token through the simulator. The clearing half is added once Drizzle and Pour's clearing milestone exists, as Allowance does for its scenario B14. Both halves run in Allowance's `make smoke`, which starts the stacks of all three repositories.

## Considered Options

- **Two halves (chosen).** The network adapter is built and proven as soon as the acquirer API exists.
- **Wait for clearing.** One meaning for the scenario, but the adapter's last task waits a whole Drizzle and Pour milestone for one check.

## Consequences

- Until the clearing half is added, a capture through the simulator is not checked end to end.
