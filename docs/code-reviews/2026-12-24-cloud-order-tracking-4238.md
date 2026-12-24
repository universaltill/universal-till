# Review: order tracking through the cloud, on every till (ut-docs#4238)

- Date: 2026-12-24
- Scope: branch `feat/4238-cloud-order-tracking`. Decision: ut-docs ADR-0070 and ADR-0157, amendments 2026-12-24.
- Independent review: **pending**.

## The change

- The QR on the receipt and on the kiosk confirmation opens `<cloud>/o/{token}`. It shows only when the plan has
  order tracking, the till is registered and the cloud (for a replica: its main till) says the page exists.
- The push carries pay-at-counter orders still waiting for payment, and the number the customer knows. Voided
  sales are left out.
- A changed order goes up at once on its own small call (`internal/cloudsync/order_tracking_now.go`), woken by the
  notices the till already gives its linked tills. The check-in stays as the fallback.
- A replica mints the token at the tender and sends it on the sale journal; the main till adopts it.
- Removed: the till's own `/o/{token}` page, its sign-in exemption, and the LAN openings for it and for static
  files. The LAN now reaches `/api/sync/*` and `/healthz` only.

## Risks to look at

- **LAN surface** (`internal/languard`, `internal/auth`): openings are only removed. `/o` stays a reserved plugin
  route, so no plugin can take over an address printed on old receipts.
- **Sale journal**: the token is optional and validated; a bad or already used token never blocks the sale.
- **Push cap**: 2 000 rows, waiting orders first; the cloud refuses a longer list whole.
- **Quick push**: shares one lock and one state with the check-in's push; a wrong difference is caught by the
  cloud's order count, then the whole list goes. Reads only 36 h of sales, by index: the whole read took 0.3 s for
  300 000 sales on a Mac, too much for a Raspberry Pi after every sale. Not measured on a Pi.
- **Delay**: with a poor line a status can still take 2 to 10 minutes; a replica can learn of the page up to 6 h
  after its main till.
- **Release order**: either order is safe; cloud first is better. No runtime switch: without the cloud's flag
  the till shows no QR, as today.

## Tests

- Seen red first: `internal/languard`, "LAN /o/abc123: got 418, want 403" (and the static paths). The other new
  tests did not compile before the code existed; that red run was not recorded.
- Independent review of `d01ce7da2`, each fixed with a test that failed first: a reprint of an old receipt carried a
  QR that never works (now none, `TestReprintOfAnOldReceiptHasNoTrackingQR`); an order refunded in full kept its last
  status (now "cancelled" from the time of the refund, a part refund changes nothing,
  `TestOrderTrackingRefundedOrderIsCancelled`); help and page used different words for the counter in German and
  Arabic, and the Arabic kiosk said "table" where English says "counter". New test for the receipt setting on a
  replica (`TestReplicaMintsOnlyWhenAQRWillBeShown`).
- Quick push, seen red first against a do-nothing loop: `not within 5 s: the whole list once`; `orders board: asked =
  false, want true`.
- Second driven run, with the quick push: 1.3 to 4.7 s from the action to the phone (18 measurements: new order,
  payment, status tap on either till). A change is about 240 bytes; 75 idle seconds made no tracking call; a tap with
  the cloud off answered in 3 ms and the change arrived 14 s after the cloud came back.
- Third driven run, with the final code of both repos: 0.5 to 4.7 s (18 measurements).
- First driven run, before it, 2026-12-24: local cloud (SQLite), a main till, a replica joined to it, 390 x 844 browser.
  Replica kiosk order, pay at the counter: the phone showed "not yet", then "Waiting for payment at the counter"
  (90 s), kept it while the cashier took the payment on the main till, then "Order received" (115 s) and "Ready"
  (89 s). A sale rung up on the replica reached the page in Farsi, right to left, after 136 s, and its change to
  "Preparing" after 134 s. The phones asked only the cloud host; no cookie; an unknown token answered 404.
- Red on the author's machine only: `TestChannelOrderVendoredSchemaIsCurrent` and `guard-sdk-hostfns.sh` compare
  with the neighbouring ut-docs checkout, which was out of date. The vendored schema equals ut-docs `main`.
- Not run: the full Playwright suite; a real phone; a printed receipt.
