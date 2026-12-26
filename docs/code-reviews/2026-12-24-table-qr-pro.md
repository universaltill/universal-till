# Review: the table QR needs Pro

- Date: 2026-12-24. Card: ut-docs#8795. Decision: owner 2026-12-24 (online ordering is Pro);
  ut-docs ADR-0159, amendment 2026-12-24.
- **Independent review: pending.**

## What changed
- New till capability `online_ordering`, minimum plan Pro, for the table QR
  dialog. Order tracking keeps `order_tracking` on Shop.
- The dialog's message, the capability's name on the Subscription card and the
  help topic say Pro.

## Risks for the reviewer
- ut-cloud's half waits for its switch `online_ordering_pro_enabled` (off). The
  till cannot read that switch, so merge and release this change only when it goes
  on. Released earlier, a shop on Shop sees a message where the cloud still serves it.
- Codes that a shop on Shop printed stop working when the switch goes on.
- Never a sale gate: it only decides whether the dialog shows a code.
- PR 3126 (order tracking) touches the same files; the later one merges by hand.

## Tests
Red first: `undefined: CapOnlineOrdering`; the plan gate case "shop".
