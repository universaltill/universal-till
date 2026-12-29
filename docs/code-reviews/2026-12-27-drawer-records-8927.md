# Every change of the drawer reaches the signer (ut-docs#8927)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.** Follows the review of df94d55c.

## What changed
- Opening a shift with more cash than the last close left is told as `float`, with less as `difference`. A count that differs at close is told as `difference`, before the skim.
- The cash form offers "Cash put in" and "Skim to safe", so that staff can say what it is. "Adjustment" stays for a correction and is marked as not recorded.
- The day closing is noted before the Z report is printed. A late answer to an older closing no longer clears or overwrites a newer one.
- The deposit window always offers the shop's own VAT rate and preselects it.

## Risks
- Less cash at opening is booked as a difference, because nobody told the till that it was taken out. For the tax adviser to confirm.
- The day closing is noted right after the report is stored, not in the same transaction.
- Up to two questions of at most 5 seconds each when a shift closes during an outage.

## Tests
Seen failing first, then passing: opening and close with and without a change, cash put in, late answer, own rate.
