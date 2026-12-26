# Article lines for the signer (ut-docs#8926)

**Independent review: pending.**

## What changed
- `fiscal.sign.ask` carries `lines` (contract 1.20.0): article number, barcode, name, quantity, unit price, discount, amount, tax and the rate stored on the sale line. Amount and tax are the values the VAT breakdown already used; nothing is worked out a second time.
- No staff, customer or note is sent.
- No setting, no migration, no screen.

## Risks
- The payload grows with the number of lines.
- A signer that ignores the field works as before.
- Article group and unit of measure are not on the sale line, so they are not sent.

## Tests
Seen failing first, then passing: the lines themselves (discount, weighed article, takeaway rate), no person in the payload, and that lines, vouchers and service charge add up to the VAT breakdown per rate, with prices including and excluding VAT.
