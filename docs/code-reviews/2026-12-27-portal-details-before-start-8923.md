# The owner confirms the portal details before the start receipt (ut-docs#8923, #8922)

**Independent review: pending.**

## What changed

- **Start receipt.** The export takes the shop's name, address, tax number and VAT number from the provider's portal, and the till cannot read them there. The owner must tick that they are right. The card shows what the till has, also the tax number typed at setup, or that it was not entered on this till. A shop without a VAT number can tick honestly. Once asked, the answer is noted even when the page is closed.
- **Undo** under Recent changes no longer empties the shop's name or address while it sells for real, and never turns real sales on against the rules.
- **An additional till** gets a server error, not "details missing", when the main till cannot read its settings.

## Risks

- A live account whose queue already runs does not pass the start card, so its owner is not asked.
- The four new texts are legal texts and wait for approval.

## Tests

`fiscal_start_receipt_test.go` and `recent_changes_test.go`, seen red first. The changed error answer for an additional till has no own test.
