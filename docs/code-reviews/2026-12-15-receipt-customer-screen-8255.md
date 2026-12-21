# Code review: the selected customer on the on-screen and return receipts (ut-docs#8255, 2026-12-15)

Branch `fix/8255-receipt-customer-screen`. Bug: the shop ticked "Print the customer (name and address)" in the receipt designer and selected a customer at the sale, but the receipt shown after payment had no customer block. Sonnet 5.5 wrote the code. Opus 5.5 did the Architect brief and the independent review. Separate agents ran the Tester and UX checks.

Pre-flight: review record (this file) added. `web/help/en/designer.md` updated (step 3: the block also shows on screen, in the browser-printed copy and on a return's receipt). Docs-shots: `make docs-shots` run; `manifest.json` refreshed for the designer topic and the two surface files only. The PNGs were left untouched because no screenshot shows the new block, and this container's PNGs differ from CI's renders. `reference/` n/a (no reference page covers the on-screen receipt's content). `en.json` n/a (no new key; like the paper receipt, the block has no label). Migration n/a. README n/a. ut-cloud: n/a (it reads no sale `customer_id`). Follow-up: deferred → ut-docs#8300 (one receipt renderer for preview, screen, print; needs an ADR).

## Root cause

- Tender already saves the customer on the sale, and `receipt.show_customer` was read correctly. Only the paper path used it, though (`buildReceiptDocIn`), and the designer preview renders that same paper document.
- The on-screen receipt is a separate renderer (`renderReceipt` → `web/ui/partials/receipt.html` `receipt_body`). It never received the customer and had no block for it.
- Returns: the refund's sale input set no `CustomerID`, so a return's receipt could never show the customer.
- The till has no PDF or email receipt (only invoices). Browser print prints the screen card. Satellite tills run the same code.

## What shipped

- `internal/pages/print_api.go`: new `receiptCustomerLines` helper (gated by `ShowCustomer`, reuses `SaleCustomerReceiptLines`, returns nothing on error). Paper and screen both call it, so they can't drift.
- `internal/pages/pos_api.go`: `withCustomer` render option, passed by `completeTender`. The browser-print copy gets the block too.
- `web/ui/partials/receipt.html` + `web/public/app.css`: a `receipt-customer` block under the receipt number. One `<p dir="auto">` per line, logical properties, `overflow-wrap:anywhere`.
- `internal/pages/refund_page.go`: the return carries the original sale's customer. This is best-effort: if the lookup fails or the customer was erased, the field stays empty and the refund still goes ahead.
- `internal/data/pos_repo.go` (review fix M1): for a return, `InsertSale` checks inside the save transaction that the customer still exists (`liveCustomerExists`), and drops it if not.
- Tests: `receipt_customer_screen_8255_test.go` covers render and escaping, the print copy, helper off/none/erased/error, paper vs screen parity, tender with the setting on and off, and no block in a suppressed shadow-pilot response. `refund_customer_8255_test.go` covers a return with a customer, without one, with an erased customer, and with the customer erased mid-refund.

## Verification

- Tester (independent Sonnet), mutations: removing the template block, the `withCustomer` wiring, the `ShowCustomer` gate or the refund `CustomerID` each fails at least one new test.
- Tester gate: `go test ./internal/pages/ -timeout 30m` passes (644 s). `go build`, `gofmt` and golangci-lint are clean. The i18n, RTL, help, compliance, data-access, no-showmodal, fixed-dates and private-repo-links guards pass. `guard-docs-shots.sh` passes after the manifest refresh.
  - `guard-never-register.sh` fails in this container on main too. It has nothing to do with this change.
- Driven run on a seeded till, at 1024x600 and 390x844: with the setting on, the receipt shows the customer's name and address under the title, with no horizontal overflow. With the setting off there is no block. A refund of that sale records a return carrying the customer. The customer was attached through `POST /api/basket/customer`, not the picker UI. No printer, dark theme, fa/ar or de check was done.
- UX §7: PASS. The placement matches the paper order, and the block needs no label. RTL and wrapping are fine. The self-order kiosk is unaffected (it is reached only from the cashier tender handler).
- Reviewer TDD re-check: the template block and refund `CustomerID` reverts both fail. Orchestrator re-check of M1: with the `InsertSale` change reverted, `TestRefund_CustomerErasedMidRefundStillRecorded8255` fails with `FOREIGN KEY constraint failed`. Restored, all `8255` tests pass.
- Fix round: the full `internal/pages` (607 s), `internal/data` and `internal/pos` packages pass. golangci-lint `./internal/...` reports 0 issues. The data-access, docs-shots and fixed-dates guards pass.

## Findings (independent review, Opus 5.5: approve with fixes)

1. **Medium (fixed). A refund could fail after the money had moved.** The customer was looked up before the PSP refund and fiscal signing, and the return is saved later. A customer erased in between made `InsertSale` hit the `sales.customer_id` foreign key, so a card refund that had already paid out became `refunded_not_recorded`. Fix: the existence check inside the save transaction, plus a test that erases the customer from `refundBeforeFiscalSignHook`.
2. **Low (accepted). The return shows the customer's current address**, not the one from the sale's time. This is the same source the paper receipt uses. Snapshotting addresses belongs to ut-docs#8300.
3. **Low (fixed). No test for the shadow pilot.** Added `TestTender_ShadowPilotSuppressedShowsNoCustomer8255`.
4. **Nit (fixed).** The new helper sat between `buildReceiptDocIn`'s doc comment and its `func` line.

Checked and fine: customer text is escaped (`html/template`). No path to the kiosk or customer display. The paper refactor behaves exactly as before. Last-visit and phone lookup count sales only. Customer history already links returns. `sale.completed` carries no customer id. Core has no loyalty keyed on the customer. An erased customer can't reappear on a return.

## Verdict

Approved after the fix round. Deferred: ut-docs#8300.
