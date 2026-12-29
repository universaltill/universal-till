# The till obeys the switch for real signing (ut-docs#8924)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- The till stores the cloud's answer `de_fiscal_production` and passes it, with the test-shop mark, to additional tills. An answer without the field, or not a boolean, changes nothing.
- Real sales need: switch on, and the shop known not to be a test shop. Anything unknown is a no; no override opens it. Other countries are unchanged.
- "Real sales" cannot be turned on without that, on any path (settings page, additional till, cloud directive).
- Sale and refund texts, and the lasting notice, say when it is the switch.

## Risks
- A till that was never online after the switch went on, or was restored, refuses real sales until it is online once.
- When staff turn the switch off, a shop that takes real sales stops at its next contact with the cloud, also in the middle of a day. That is the intended meaning.
- The cloud side (ut-cloud, same card) must be live before any shop turns real sales on in Germany.

## Tests
Seen failing first, then passing: every combination of switch and test mark, read errors, relay to additional tills, an older main till, all writers of "real sales", texts for a proven shop and a new account. Fixture shops with real sales on now carry the two values.

## The sale path and the plan package
The gate first imported `internal/entitlement` to read the switch, and the guard of ADR-0060 stopped it. Now `internal/fiscal` reads the two stored answers by their own names, and a test compares the names. To check in review: the sale gate does depend on a value from the cloud here. It is not the plan; a missing answer keeps the last one, and an ended or unpaid subscription does not change it.
