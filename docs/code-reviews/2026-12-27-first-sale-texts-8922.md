# Refusals that name the real reason (ut-docs#8922)

**Independent review: pending.**

Six points of the German reader, ordered for 0.47.0.

## What changed

- **First signed sale.** The setup page says what the till really accepts: paid in cash, no tip, no gift voucher. The refusal names the tip or the voucher. `firstSaleProblem` accepts exactly what `firstSaleAllowed` did.
- **Refund or cash movement before it.** The till says that the first signed sale is missing. Before, it said that no signing device is set up.
- **Real signing not switched on.** The texts say not to take real sales until it is on.
- **Bottle deposit.** Staff are told to call the manager before they take or refuse the bottles. Whether a shop may refuse them is a question for the legal read.
- **Signed, not saved.** The problem text showed 1.20 EUR as "120 EUR". It now prints money like the manager's list.
- `recordFiscalDayClose` was used by tests only and moved there (dead code guard).
- Eight texts about signing are now marked `review: legal`.

## Risks

- All changed and new texts wait for the legal read.
- The rule itself is unchanged: which sale opens the gate is still decided in `beginFirstSale`.

## Tests

`TestSigningProof_TheRefusalNamesTheReason`, and `TestFiscalSignedNoSale_ProblemShowsMoney`, seen red first; the existing first-sale tests are unchanged except for the renamed function.
