# Leave "signing card" when there is no card (ut-docs#8922)

**Independent review: approved by ad3a97d81f805be1e at bc91e678a620559cfc4df0529471279ab4b6c93a.**
**Independent review: approved on bd9eb81c81afd6bd4e3ed89c1b16eb033c26252e (2026-12-26, second Opus reader). LOW, open: a setting that cannot be read counts as no card.**

## What changed
A till with "signing card" stored, in a build without a card driver, could never change its provider: the page always asked to finish an open transaction and to export the card.
- No driver in this build and no trace of a card on this till (serial number, setup date, configured mark): the change is allowed. Open shift and open sale still block it.
- Every other unreadable card still blocks the change, with one truthful reason instead of the two guesses.

## Risks
A card that was set up in a way that left none of the three traces would not be asked for. The setup wizard writes all of them in one step.

## Tests
Seen failing first, then passing: the POST to "none" and to fiskaltrust without a card; stored serial, setup date, configured mark, and a build with a driver but no card stay refused, and the page shows the reason. The existing test for leaving a card after its export is unchanged. No real card was used.

## Addition 2026-12-27
A stored mark that cannot be read is an error and the provider stays; before, it looked like "no card". The mark is read as everywhere else ("true", "1", "on"). Both seen failing first.
