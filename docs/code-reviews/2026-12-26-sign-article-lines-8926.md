# Article lines for the signer (ut-docs#8926)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- `fiscal.sign.ask` carries `lines` (contract 1.20.0): article number, barcode, name, quantity, unit price, discount, amount, tax and the rate stored on the sale line. Amount and tax are the values the VAT breakdown already used; nothing is worked out a second time.
- No staff, customer or note is sent.
- Contract 1.24.0 (2026-12-27): a line sold to take away says `takeaway: true`, by the rule CompleteSale uses: the lines decide, and the sale's own "takeaway" counts only when no line says anything.
- Contract 1.25.0 (2026-12-27): `group` (category) and `unit` (`each` or `kg`), read from the catalog when the sale is signed. fiskaltrust lists both as mandatory for its DSFinV-K export (docs.fiskaltrust.eu, Germany, "DSFinV-K Generation", Table 1).
- No setting, no migration, no screen.

## Risks
- The payload grows with the number of lines.
- A signer that ignores the field works as before.
- Group and unit are not on the sale line. A return carries the group the article has today, not the one of the day of the sale.
- A return written by a till from before order types per line does not say takeaway; its rate is right, only the mark is missing.

## Tests
Seen failing first, then passing: the lines themselves (discount, weighed article, takeaway rate), no person in the payload, and that lines, vouchers and service charge add up to the VAT breakdown per rate, with prices including and excluding VAT. Takeaway: dine in, mixed, only the sale says it, lines against the sale. Group and unit: with and without a category, weighed, an article that is gone, a line without an article.
