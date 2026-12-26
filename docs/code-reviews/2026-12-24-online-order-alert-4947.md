# Alert for a new online order on the till (ut-docs#4947, #4724)

Independent review: 2026-12-24; its findings are fixed below, a second look is pending.

## What changed
- The strip on every staff screen also pins web shop orders nobody has handled: status `new`, or partly refunded
  before anyone accepted it, with no accept or cancel queued. It clears when someone accepts or cancels, here, in my. or at the online shop, and returns when
  the online shop refuses the accept.
- A new order sounds once. The browser remembers it, so opening the next page is silent. If sound is blocked, it
  plays after the first touch.
- `channel_orders.alert` (this till only, never synced) switches it. Default **off**; the button is on Online orders.
- Help topic `channel-orders`, six new texts with translator notes.

## Choices
- Everyone signed in sees the alert. **Open** needs the same right as Online orders (Reports), so a cashier is told
  to ask a manager. Who may accept an order did not change.
- Main till only: an additional till records no online orders.
- Not in the settings registry, so it cannot be changed from my. That would need the ut-cloud mirror first.

## Risks
- **Personal data:** the strip shows the order number only.
- **Load:** two indexed counts on a poll that already runs. While an order waits it runs every 5 s, not 30 s, as
  for a delivery order.
- **Space:** with a delivery alert too, two strips take about 210 px of a 1024x600 screen. Checked by eye; the
  sale stays usable.
- After the switch is turned on, old orders left at `new` appear at once, until someone handles them.
- Not built: who handled it and when, a reminder after N minutes, quiet hours, device push (#3613).

## Tests
`internal/pages/online_order_alert_4947_test.go`, `e2e/unit/online-order-alert_test.js`, and a real till driven in
Chromium at 1024x600 and 390x844 with seeded orders. `internal/data`, `internal/auth`, `web` in full.
`internal/pages` in full hit Go's 10 minute limit on a loaded machine with no failure before it; the related tests
passed on their own. CI must run the full package.
Red first: `TypeError: d.isNewer is not a function`; then
`TestSettingScope_EveryUsedKeyIsClassified: 1 settings key(s) are neither per-till nor shop-wide`.
Guards from `ci.yml` run locally, except three that need Linux tools or a pull request
(apt sources, armv7 seccomp, cloud mirror link). `guard-sdk-hostfns` fails against the old ut-docs checkout on this Mac; this change does not touch
the SDK or the host functions.

## After the independent review
- **M3** An order partly refunded before the accept left the alert. It now stays. The order keeps the status partly
  refunded through every step, so an applied answer now records the step (`AnswerApplied`), or the alert would return.
  Red: `the order nobody accepted is gone, or the accepted one is back`.
  Known rest: such an order accepted in my. stays pinned here until someone also taps Accept on the till. The order
  message to the till has no step field, and an older till would refuse a new one.
- **Low, sound once** and **clock ahead.** What was announced is remembered by order id, not by time. Seven unit tests;
  each of four mutations (never stored, a blocked sound counted as played, announced again, kept list not updated)
  fails at least one of them. An order that waits again after a refused accept now sounds again.
- **B1** The help pictures were taken again with `make docs-shots` in a Linux container with the reference fonts.
  The page shows the same content as before (demo data only; the harness till has no main-till role, so the switch is
  not in the picture). All 276 pictures differ only in text anti-aliasing between machines, so only the manifest is
  committed, as on `main`.

## Follow-up after the second review (2026-12-24, separate PR on top of #3125)
- **N4** An order partly refunded before anyone accepted it, then accepted in my. or shipped at the channel, left
  the alert only when someone also tapped Accept on this till. The order message carries only the status, which
  stays partly refunded. Now a newer revision whose refund total did not move counts as someone's action elsewhere,
  and the order leaves the alert. A further refund moves the total and keeps it pinned.
  Red: `accepted in my. (a new revision, the refund unchanged), yet still pinned on the till`. With the refund
  check removed: `a further refund unpinned the order`.
  Known rest: a channel edit of such an order that changes no refund (rare before an accept) also unpins it.
- **Low** The till's own answer never moves a delivery order's rank by the web shop rule. Red with the delivery
  exclusion removed: `a delivery order's rank moved to 1 by the web shop rule`.

## Third review (2026-12-24, R3, same PR, not merged)
- **R3** The revision rule above is withdrawn: a note, an order edit or a payment change also moves the revision
  without moving the refund, so an alert nobody handled could vanish. The order message gains an optional `step`
  (`accepted`, `picked`, `packed`, `shipped`; ut-docs `channel-order-v1.json` and sales-channel-v1 §5.1, Proposed):
  the furthest step the order reached, wherever it was taken. The till moves a part-refunded order to it, never
  back, also when it first sees the order. Until the cloud sends `step` such an order stays on the alert (the known
  limit). An unknown step or one that is not a string is refused like any malformed field.
  Red: `a new revision without a step unpinned an order nobody handled`; first seen:
  `an order already shipped at the channel is pinned as new`; decoder (mutation): `step "accepted": "", read ""`,
  `unknown step: want a refusal`.
