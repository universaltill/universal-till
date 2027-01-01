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

- "calm": asked as a page opens, or after the person's own press. No timer. Applies to: pairing request,
  link this till, test shop, name your shop, notice to read, shop details, payments need a look, move
  request. The Android night update notice follows the same rule.
- As a page opens inside the shell, a notice is asked again only if it shows something or its last
  answer is older than `data-max-age`. Quick taps on the rail cost no extra requests.
- An answer that comes after a touch, or more than 2 s after the page opened, is dropped. The next
  page asks again.
- "urgent" keeps its timer and may appear at once, but does not go by itself: the critical platform
  notice (ADR-0176) and "this till was replaced" (sales here reach nobody).
- A pairing request pushed from outside no longer opens the top notice on an open page. The list on the
  Tills page still updates at once.

## Left as it is

- The delivery strip appears and goes at once: an order has an answer deadline.
- The important-notice toast in the product grid (ten seconds, ADR-0176) still moves the tiles.

## Tests

`e2e/tests/page-notices-hold-still.spec.ts` (real page and htmx, played answers, controlled clock) and
`TestNoticesAboveThePageHaveNoTimer`. Both were red before the fix.
