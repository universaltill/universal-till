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

## Second review (2026-12-24, Fable): changes and their tests

- T1, red: `check-in without the page: 1 changes calls, 1 lists; want 0 and 2`; the fallback case "old cloud,
  401": `not within 5 s: a second whole list`. The changes call runs only while `order_tracking_page` is true,
  on the check-in too; an uncoded 401 on it counts as an older cloud.
- T2: tests for the settle time, the 2 s gap, 401 with a code and 403 not retried, 429 and 503 retried, an old
  cloud asked once, removed tokens sent, the per-call timeout (`order_tracking_review_test.go`). Mutants
  killed: gap 0, settle 0, timeout off, 401/403 retried, 429 not retried, old cloud asked every time, removed
  not sent, changes call without the flag, uncoded 401 not read as old, tap after refund ignored. Survives:
  dropping the jitter from the loop (the jitter function itself is tested: `only 1 different waits in 50`).
- T3, red: `not within 5 s: the tap and the void`. A status set after a full refund shows; a voided sale is
  sent as cancelled from `voided_at` (SQL in `liveTrackedOrdersQuery`).
- T4, red: `the check-in's tracking step took 30.16s behind a hanging cloud`. One 10 s deadline for the step;
  the turn is a channel, so waiting for it ends with the deadline.
- C2, red: `15 days since the last change preparing`. `pos.OrderTrackingVisible`: an open order 14 days after
  its last change (`OrderTrackingOpenExpiry`); its table test changed from "live regardless of timestamp".
- Help in five languages: a void and a status after a full refund.
- Fixed test dates of 2026-08-28 became yesterday (past 14 days now).
- Merged `origin/main` again; the docs-shots manifest takes the merged `internal/pages/init.go` hash, no pixel
  changed.

## Third review (2026-12-24, Fable): the till's part of N4 to N6

- N4, red: `tracking base = "https://cloud.example" while the cloud refuses this till`; `not within 5 s: the
  refusal remembered`. A `403 main_till_required` on either tracking call is kept in
  `cloudsync.order_tracking_refused`; the main till then prints no tracking QR and the receipt designer tells
  the manager why (new string, help line in five languages). The next list that gets through clears it.
- N5, red: `not within 5 s: a whole list after kept_newer`. A changes answer with `kept_newer` above 0 makes
  the till send its whole list at once, which the cloud writes as it is.
- N6, red: `the check-in waited 3.00469s for its turn`. The check-in's deadline is its own variable
  (`orderTrackingCheckinTimeout`, 10 s), so the test can make a quick call hang longer than the check-in may wait.
- Mutants killed: the turn ignoring the deadline, kept_newer ignored, the refusal not remembered, the refusal
  never cleared.
- Not done: the notification centre row (the centre is off by default per till); the notice is the designer
  note and the help topic.

## Fourth review (2026-12-24, Fable): F2 and F3, till part

- F2, red: `refused "main_till_required": relayed order_tracking_page = true, want false`. While the cloud
  answers `main_till_required`, the entitlement the main till relays over `POST /api/sync/cloud-device` says no
  page (`entitlement.ReadCached`), so additional tills and kiosks stop printing the QR at their next vouch (every
  6 hours at most). The key `cloudsync.order_tracking_refused` is now declared in `entitlement`
  (`KeyOrderTrackingRefused`, `OrderTrackingRefused`), so the relay reads it without importing cloudsync. Help
  topic, five languages: the additional tills and kiosks stop too.
- F3, tests for the surviving mutants, each killed: any 403 remembered (`a 403 plan_required remembered as
  "main_till_required"`); the changes call's refusal not remembered (`the changes call refused and remembered`
  never true); the designer's main-till notice on a replica (`replica designer note =
  "designer.receipt.tracking_qr_main_till_required", want the plan note`).
- The cloud now answers `409 token_conflict` when two shops race one new token: the changes call already falls
  back to the whole list on 409, and a refused whole list is sent again at the next check-in. No till change.

Risks: a replica can print the QR for up to 6 hours after its main till is refused (the vouch interval).
