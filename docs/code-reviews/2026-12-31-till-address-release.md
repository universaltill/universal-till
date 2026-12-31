# Till address release: one pull request for four pieces

Joins the place data (#3221), the Shop details form (#3222), the three address
levels and the local place names. #3221 and #3222 had their own reviews
(`2026-12-31-open-reference-data-8845.md`, `2026-12-31-shop-details-country.md`).
This is the independent review of the other two parts, by an agent that did not
write them. **Verdict: ship after the fixes below;** each had a failing test first.

## Fixed

- **A right postcode was emptied.** Picking a region emptied every postcode the
  data does not have, although nothing said it was wrong. Now only a postcode
  known to be elsewhere goes.
- **A country without data emptied the address.** "It is not in Finland" was said
  with no data of Finland on the till. Now nothing is emptied until that data is
  there (`pack` in the lookup answer); then the check runs once.
- **Text typed during the check was lost.** The check emptied the box, also when
  something else had been typed meanwhile. Now only the value it asked about goes.
- **A region typed by hand was replaced** when a town was picked from the list.
- **A missing region counted as another region**, and only the first five places of
  a postcode were looked at (`RefReader.Known`).
- **The lists opened behind the on-screen keyboard** on a phone. They are lifted
  above it now (`UTOSK.reveal`).
- A found address that says "Bavaria" selects Bayern instead of adding a second
  row. The region box does not turn into a list under somebody who types in it.
  The form folds letters as the till does.

## Checked, no finding

Offline: every answer is a read of a local file. Without a pack all boxes are
plain text. The server takes any region, town and postcode within its length
limits, refuses control characters, and refuses an unknown shop country. Address
lines 1 to 4 and the region survive a save, the PIN prompt and a refused save.
Place names are written as text, never as HTML. Phone width 390 px, right to left
and German: same box widths, nothing wider than the screen.

## Why CI was red

- #3221 `build`: the manual pictures were older than the changed screens and the
  About topic. New pictures are in this pull request.
- #3221 `desktop-darwin`: no macOS runner took the job ("not acquired by Runner");
  no step ran. Nothing in the code.
- #3222 `test-rest`: two message keys were named like setting keys (`f3c944ab2`).
- #3222 `playwright (default-3)`: the country was the last box of the address, so
  its open list lay over **Contact name**, and the click waited for ever. With the
  country first, the next box is beside it. On a phone the list still lies over
  the next box while it is open, as any such list does; a tap beside it closes it
  (tested).

## Tests

Go tests of the changed packages, lint, the guards, the German render and length
checks and the affected browser specs pass. Seen on the way, not from this change:

- `portrait-no-clip-sweep-3060` (360x800, German, Reports) scrolls 12 px sideways
  on a Mac when the whole spec runs; unchanged main does the same.
- `TestPower_WrongPINAndLockout` failed once in the first full `internal/pages` run
  and passed in the second. Cause not established.
- `guard-sdk-hostfns.sh` fails locally against an old docs checkout.
