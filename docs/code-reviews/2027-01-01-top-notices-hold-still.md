# Notices above the page do not move it under a finger

Date: 2027-01-01. Status: written by the author (Claude Opus 5.6), not independently reviewed yet.

## What happened

On a tablet, in Settings, Software update, the reminder "Add your shop's address and contact details"
went away by itself. The page moved up about 78 px and the tap hit "Update automatically" instead of
"Update now".

## Cause

The notices above the page ask the server on a timer (30 to 300 s) and are carried from page to page
(`hx-preserve`), so opening a page did not ask again. The server never shows this reminder in Settings, but
it was carried there from another page. The next timer answer was empty and removed it. The same
timer put it on a page that was already open.

## Rule now (`data-page-notice` in `base.html`, glue in `app.js`)

An answer takes its place only:

- as a page opens (within 2 s, before any touch);
- after the person's own press on the notice;
- after a quiet minute: no touch, no sale and no dialog open;
- if it is "urgent", also at any time the hand has been off for a second.

An answer that may not yet is kept for up to 5 minutes and takes its place at the first such moment, so a
slow till shows it as the next page opens. An answer that says a notice is over makes it blank in its
place at once; its room closes at the next such moment. So a pairing notice does not outlive its request.

- Urgent, with their timer: the critical platform notice (ADR-0176), "this till was replaced", and "card
  payments need a look" (money; a finished sale is not a page opening).
- Calm: pairing request, link this till, test shop, name your shop, notice to read, shop details, move
  request, Android night update. Asked again as a page opens (if showing, or older than `data-max-age`),
  while showing, and when the till is quiet. Quick taps on the rail cost no extra requests.
- `data-not-on` names the pages a notice is not meant for. It is not carried there. A Go test pins the
  list; the handlers' own rule stays the authority.

## Left as it is

- The delivery strip appears and goes at once: an order has an answer deadline.
- The important-notice toast in the product grid (ten seconds, ADR-0176) still moves the tiles.

## Tests

`e2e/tests/page-notices-hold-still.spec.ts` (real page and htmx, played answers, controlled clock) and
`TestNoticesAboveThePageHaveNoTimer`. Both were red before the fix.

## Review, 2027-01-01

An independent review sent the first version back: the payments line could stay unseen all day on the sale
screen, answers slower than 2 s were never shown, a reminder could get stuck on the sale screen, and a
pairing request was missed there. The rule above is the corrected one; each point has a case in the spec.

## Independent review, 2027-01-01

Round 1 (332428ff0): fix first, four findings (payments line unseen on the sell screen; late answers dropped; a stuck reminder; a
missed pairing request). Round 2 (7e51dfd72): SHIP, with two low points left open:

- `show()` in `app.js` puts the new notice in by hand, so `hx-preserve` inside it does not work: a till name typed in "Link this till"
  goes back to the default when the answer changes while nobody types for a minute.
- An answer a few minutes old can show for a moment as the next page opens, until the fresh one arrives.
