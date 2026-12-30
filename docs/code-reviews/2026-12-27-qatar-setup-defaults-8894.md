# Review record: Qatar set-up defaults and no empty tax rows at 0% (ut-docs#8894)

PR #3189. Built and tested by the card's assignee; reviewed by an independent
reviewer agent that wrote none of it. The owner approved the review and merge
on 2026-12-27, knowing the receipt rule reaches every shop at a 0% standard
rate.

## Findings
1. **Must fix, fixed.** In a 0% shop the "Vouchers issued" row was hidden with
   the tax rows, so a 12.00 item plus a 25.00 gift voucher showed TOTAL 37.00
   with nothing explaining the 25.00 (the row exists for ut-docs#5739). Paper
   and the older screen card now leave out only Subtotal and Tax. Help text
   corrected.
2. **Must fix, fixed.** The `withTaxRows(...)` call in the tender handler had
   no test. Added; its 0% case fails when the call is removed.

## Accepted
- A zero-tax sale made at 20% loses its Subtotal and Tax rows if it is
  reprinted after the shop goes to 0%.
- A tax that rounds to 0.00 in a 0% shop hides the rows.
- The designer preview still shows the tax rows for a 0% shop.

## Checked
- Taxed sales, mixed baskets and refunds keep their rows; invoices and fiscal
  signing text do not use this rule; no setting of an existing shop changes.
- The migration: new file, pinned checksum. It was 180 at review; renumbered to
  185 on 2026-12-30 after tills 0.47.0 and 0.48.0 shipped 180 to 184. Only the
  number changed.
- Both new tests failed before the fix (visible rows 1200, TOTAL 3700) and pass
  after it. Broad receipt/print/tender/voucher run: 1208 passed, 1 failed on a
  wrong assertion in the new test; corrected, and the related set passed again.
- The fixes were read by the orchestrator, not by the reviewer agent again.
- Not run: a real printer; full `-race` locally (machine overloaded, CI runs it).

## Brought onto main after 0.48.0 (2026-12-30)
- One conflict, the checksum list. The migration's pinned checksum is the same
  as at review, so its content did not change.
- New on main since the review: German receipts always name the VAT rates
  (ut-docs#8922). Those rows do not use this rule.
- Full `internal/pages`: 9297 passed, 2 skipped, 0 failed. db, data, config,
  httpx, localetag pass.

Pre-flight: help topic updated; no new keys; no screenshots change.
