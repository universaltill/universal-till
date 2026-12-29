# A sale that is signed is also stored (ut-docs#8926, #8925)

**Independent review: pending.**

In the sandbox run of 27 December one sale was signed and then refused, because its voucher number was too long. The signed records then held 1.20 more than the shop's books.

## What changed

- **Trial before signing.** `pos.CheckSale` runs the whole store step in a transaction and rolls it back. The till does it before it asks a signer, for sales and refunds. Without a signer nothing changes.
- **Cancellation after signing** (`fiscal_sign_cancel.go`, migration 182). When storing fails although the trial passed, the till asks the signer to cancel the sale. It repeats the same request every 15 minutes for 48 hours. ADR-0044 amendment, **Proposed**: the German plugin does it in the sandbox only. In production the entry stays with the manager, as before.
- **A refund the card provider already paid out** skips the trial and is never cancelled. The money moved, so its signed record is right. What was signed for it is not kept, so nothing can be sent.
- **A sale the till has after all** is never cancelled: the store step can report an error although the sale was saved.

## What the trial touches

Only the database, and nothing of it stays. `internal/pos` imports no printer, drawer or plugin bus. The question to the main till for an order number is skipped. The test compares every row of every table, so also the receipt and order counters.

One exception: when a receipt number is taken already, the counter is set right outside the transaction. The sale itself would do the same.

## Risks

- One more database transaction per signed sale. On a Mac with 200,000 past sales it takes 5 ms on average, 10 ms in the slowest twentieth; the numbers for a slower machine are in the pull request.
- A refund the card provider paid out has no trial, so there nothing is refused earlier than before.
- After three cancellations that did not get through, the round ends. They stay on the manager's list.
- A shop that never closes its day looks through all its past sales for a free order number. That search was there before; now it runs twice per signed sale.
- Between the signature and the note of it the till can stop. Then nobody knows whether the sale was signed, and a manager sees it, as before.

## Tests

`check_sale_test.go`, `fiscal_sign_check_test.go`, `fiscal_sign_cancel_test.go`, `refund_leg_journal_test.go`. New ones were seen red first, except `check_sale_test.go`, which tests a new function.
