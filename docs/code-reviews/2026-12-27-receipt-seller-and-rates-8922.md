# Receipts of a signing market name the seller and the VAT rates (ut-docs#8922)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
A receipt in a market whose sales are signed (Germany) always shows the seller's full name, its address and the amount at each VAT rate. Until now the address and the rates were printed only when the shop had entered a VAT number, so a shop without one gave neither.

Sources, read 2026-12-27: KassenSichV section 6 sentence 1 numbers 1 and 5 (https://www.gesetze-im-internet.de/kassensichv/__6.html), UStDV section 33 sentence 1 numbers 1 and 4 (https://www.gesetze-im-internet.de/ustdv_1980/__33.html).

## Risks
- Name and address come from the invoice settings (seller name, seller address). When they are empty, nothing can be printed; a separate gate keeps real sales off until both are entered.
- A line at 0 % shows the rate 0 %, not a note about a tax exemption. The wording of such a note waits for the legal read.
- Other markets are unchanged; the test for "no VAT number, nothing changes" still passes for them.

## Tests
Seen failing first, then passing: name and address once, both rates, with the tax rows switched off and no VAT number; not twice when the header already has the name; the same for a refund, a practice sale, a copy and a second language.
