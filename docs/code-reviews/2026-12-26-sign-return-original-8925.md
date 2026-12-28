# A return names its original sale for the signer (ut-docs#8925)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- `fiscal.sign.ask` carries `original_sale` on a return that belongs to a sale (contract 1.21.0): its id, whether the signing account in use now signed it, and whether this one return gives back the whole sale.
- One read on the original sale, only for a return and only when a signer is active. A failed read is logged and says "not signed, not full".

## Risks
- A stored signature does not name its account. The till compares its time with the start receipt of the account in use. After a restored till, or with another kind of signer, it says "not signed" and the signer names no original.
- `full` compares totals. A sale of 2.00 with a return of 2.00 is full; a second part return that completes the sale is not.
- The sign format of a return is the add-on's matter and is not proven with the provider yet.

## Tests
Seen failing first, then passing: sale, return without a receipt, whole and part return of a signed and an unsigned sale, the rest of a sale after a part return, unknown sale, a sale signed before the account in use started, another account.
