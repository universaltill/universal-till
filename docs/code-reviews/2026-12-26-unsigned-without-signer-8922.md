# A sale that nothing signed is declared (ut-docs#8922, ADR-0241 point 6)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**

## What changed
- In a market where the shop chooses its signing provider (Germany), a sale or refund that no add-on signed is now declared: marker in the journal, in the list of unsigned sales and in the export, and the existing line "TSE not accessible. This receipt was not signed." on the receipt. This covers a removed or disabled add-on, and one that is not set up and gives no opinion. Before, such a sale looked like a signed one.
- For a shop that takes real sales it also opens an outage record with the new cause "No signing add-on was active or set up", and warns the owner. A practising shop gets the marker and the line only.
- The shop goes on selling. Other markets are unchanged.

## Risks
- A practising German shop without a signing account now sees every sale in the list of unsigned sales and the line on every receipt. ADR-0241 point 6 asks for that.
- The receipt line is the approved one. The new cause text is English only and waits for the legal text review.
- Not in this change: the owner PIN and dialog for switching real sales off.

## Tests
Seen failing first, then passing: add-on gone and add-on silent, for a live and a practising shop (one marker, receipt line, outage record only when live); other markets declare nothing.
