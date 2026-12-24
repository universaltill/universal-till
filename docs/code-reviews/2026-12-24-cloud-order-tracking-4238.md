# Review: order tracking through the cloud, on every till (ut-docs#4238)

- Date: 2026-12-24
- Scope: branch `feat/4238-cloud-order-tracking`. Decision: ut-docs ADR-0070 and ADR-0157, amendments 2026-12-24.
- Independent review: **pending**.

## The change

- The QR on the receipt and on the kiosk confirmation opens `<cloud>/o/{token}`. It shows only when the plan has
  order tracking, the till is registered and the cloud (for a replica: its main till) says the page exists.
- The push carries pay-at-counter orders still waiting for payment, and the number the customer knows. Voided
  sales are left out.
- A replica mints the token at the tender and sends it on the sale journal; the main till adopts it.
- Removed: the till's own `/o/{token}` page, its sign-in exemption, and the LAN openings for it and for static
  files. The LAN now reaches `/api/sync/*` and `/healthz` only.

## Risks to look at

- **LAN surface** (`internal/languard`, `internal/auth`): openings are only removed. `/o` stays a reserved plugin
  route, so no plugin can take over an address printed on old receipts.
- **Sale journal**: the token is optional and validated; a bad or already used token never blocks the sale.
- **Push cap**: 2 000 rows, waiting orders first; the cloud refuses a longer list whole.
- **Delay**: a status reaches the phone after up to about 2 minutes; a replica can learn of the page up to 6 h
  after its main till.
- **Release order**: either order is safe; cloud first is better. No runtime switch: without the cloud's flag
  the till shows no QR, as today.

## Tests

- Seen red first: `internal/languard`, "LAN /o/abc123: got 418, want 403" (and the static paths). The other new
  tests did not compile before the code existed; that red run was not recorded.
- Driven run, 2026-12-24: local cloud (SQLite), a main till, a replica joined to it, 390 x 844 browser.
  Replica kiosk order, pay at the counter: the phone showed "not yet", then "Waiting for payment at the counter"
  (90 s), kept it while the cashier took the payment on the main till, then "Order received" (115 s) and "Ready"
  (89 s). A sale rung up on the replica reached the page in Farsi, right to left, after 136 s, and its change to
  "Preparing" after 134 s. The phones asked only the cloud host; no cookie; an unknown token answered 404.
- Red on the author's machine only: `TestChannelOrderVendoredSchemaIsCurrent` and `guard-sdk-hostfns.sh` compare
  with the neighbouring ut-docs checkout, which was out of date. The vendored schema equals ut-docs `main`.
- Not run: the full Playwright suite; a real phone; a printed receipt.
