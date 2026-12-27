# Article lines for the signer (ut-docs#8926)

**Independent review: pending.**

## What changed
- `fiscal.sign.ask` carries `lines` (contract 1.20.0): article number, barcode, name, quantity, unit price, discount, amount, tax and the rate stored on the sale line. Amount and tax are the values the VAT breakdown already used; nothing is worked out a second time.
- No staff, customer or note is sent.
- Contract 1.24.0 (2026-12-27): a line sold to take away says `takeaway: true`, by the rule CompleteSale uses: the lines decide, and the sale's own "takeaway" counts only when no line says anything.
- No setting, no migration, no screen.

## Risks
- The payload grows with the number of lines.
- A signer that ignores the field works as before.
- Article group and unit of measure are not on the sale line, so they are not sent.
- A return written by a till from before order types per line does not say takeaway; its rate is right, only the mark is missing.

## Tests
Seen failing first, then passing: the lines themselves (discount, weighed article, takeaway rate), no person in the payload, and that lines, vouchers and service charge add up to the VAT breakdown per rate, with prices including and excluding VAT. Takeaway: dine in, mixed, only the sale says it, lines against the sale.
