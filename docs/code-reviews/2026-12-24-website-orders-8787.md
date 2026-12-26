# Review: orders for pickup from the shop's website (ut-docs#8787, epic #1418)

- Date: 2026-12-24
- Scope: branch `feat/1418-online-ordering`, on top of `feat/4238-cloud-order-tracking`. Decision: ut-docs ADR-0285 (Proposed).
- Independent review: **pending**.

## The change

- A `guest_order` directive of kind `pickup` waits on the main till (`online_orders`, migration 176; 178 on this branch, renumbered in train 2) until a person
  accepts or refuses it. Table orders are unchanged.
- Orders page, tab "Website": waiting orders with a countdown, accept with a time, refuse with a reason, order ready,
  pause, sold out until tomorrow. The strip on every screen shows waiting orders.
- Accepting makes a parked pay-at-counter order with a number and the kitchen ticket, by the same code as a table order.
  Payment is the normal tender.
- The till reports whether it takes orders, the pause and the preparation time; the catalogue snapshot carries
  `unavailable_until`.
- Everything shows only while the cloud sends `online_orders: true`. The shop also has its own switch, off by default.

## Risks to look at

- **Price**: priced again from the till's catalogue at arrival and at accept. Dearer than the customer agreed to is
  refused; cheaper is charged at the lower price.
- **Answer once**: the decision, the cloud's answer and the audit entry are one transaction; a second tap changes nothing.
- **Clock**: the till waits at most 9 minutes by its own clock. A till many minutes fast refuses orders early.
- **Lost connection after accepting**: the customer may read "not accepted" while the shop holds the order. The card says
  that the customer has not been told yet.
- **Additional till**: a payment taken there does not carry the kitchen's state over to the sale.
- **Pause**: one pause also stops the delivery platforms. The text on the screen says so.
- **Rights**: a cashier answers orders; pause and sold out need `stock_management`, the shop's switch needs `settings`.

## Tests

- Seen red first, cloudsync: `a waiting order was answered: message:bad_order status:failed`; `paused: {status:failed
  msg:bad_order}`. Pages: `outcome {Refusal:unknown_table}; an unanswered order must not be placed`; `accept = 404`.
- `TestAvailability_NoOtherCodeReadsTheField` now names the catalogue snapshot as a reader; sale paths still may not.
- Driven run: this till against a small fake cloud over the real sync call. Switch off: `paused`. Switch on: an order one
  penny dearer than agreed was refused with `price_changed`, two waited, one was accepted and the cloud got `C-1`, the
  total, the ready time and the tracking token within six seconds.
- Then the same till against a local build of the paired cloud, with a phone-size browser as the customer: on the till
  after 16 s, the customer's answer 4 s after accepting, "Ready" on the tracking page 3 s after the tap. Not driven:
  payment of such an order (covered by a Go test only), a printed kitchen ticket, an additional till.
- The repository tests in `internal/data` were written together with the code; no separate red run.

## Round 3 (2026-12-25)

| Finding | Fix | Red seen first |
|---|---|---|
| F1 "nothing to pay" for a paid order | a cancelled parked website order carries `unpaid: true`; a cancelled token that is also a paid sale or parked again shows only that | the cancelled row had no `unpaid`; a re-parked token read `cancelled` (a real bug) |
| F3 cancel on an additional till | the claim to the main till carries `purpose: cancel`; the main till marks the website order and checks in at once; a resume claim marks nothing | build (`withClaimPurpose` undefined) |
| F6 backoff | a failed check-in backs off from 45 s while website orders are on | `first failure while on: wait 4m0s, want at most 1m30s` |
| Mutants | 45 s exact; faster check-in only with the entitlement; the cancel kicks a check-in | each mutant applied by hand turns its test red |

F7, migration 178 edited in place: 178 is not on origin/main (checked 2026-12-25); no tag contains the commit that added it
(`git tag --contains` is empty) and the only remote branch with it is this one. The nightly builds `origin/main`
(`nightly.yml`, `NEW_SHA="$(git rev-parse origin/main)"`), releases are tags on main, so no released or nightly till
has the old 178. Developer databases that ran an earlier 178 from this branch need it reset (not an issue for shops).
