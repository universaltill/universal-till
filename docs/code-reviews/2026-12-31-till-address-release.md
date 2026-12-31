# Till address release: one pull request for four pieces

Joins the place data (#3221), the Shop details form (#3222), the three address
levels and the local place names. #3221 and #3222 had their own reviews
(`2026-12-31-open-reference-data-8845.md`, `2026-12-31-shop-details-country.md`).
This is the independent review of the other two parts, by an agent that did not
write them. **Verdict: ship after the fixes below;** each had a failing test first.

## Fixed

- **The form emptied typed addresses.** It took "our data does not know it" for "it
  is not there". The first fixes were not enough; see the second review below.
- **A missing region counted as another region**, and only the first five places of
  a postcode were looked at (`RefReader.Known`).
- **The lists opened behind the on-screen keyboard** on a phone. They are lifted
  above it now (`UTOSK.reveal`).
- A found address that says "Bavaria" selects Bayern instead of adding a second
  row. The region box does not turn into a list under somebody who types in it.
  The form folds letters as the till does.

## Second independent review: changes needed, done

**New rule: the form never empties or replaces text that was typed or saved.** A
value our data knows elsewhere and does not know in the new country or region gets
a calm note beside its box ("Please check: Leeds is not in our list for Germany.").
The text can be saved. The note goes when the text changes or fits.

| Finding | Done |
|---|---|
| 1. A failed answer was read as "not there" | Error or no `known`: don't know, no note |
| 2. Letters and arrow keys in the region list ran a check per step | One check, one second after the last key or when the box is left |
| 3. An address typed for the new country was emptied when its data came | Only what was in the boxes at the change is compared; nothing is emptied |
| 4. A postcode no country knows was emptied | No note |
| 5. A saved region of the person's own was replaced by a picked town | Kept, with a note when the town is elsewhere |
| 6. A region typed by hand was emptied on a country change | Kept, no note |
| 7. Old checks were not cancelled | Every country or region change cancels them |
| 8. Opening a saved address turned "Bavaria" into "Bayern" | Stays "Bavaria", and narrows the towns like Bayern |
| 9. A late postcode answer; second names before own names | Ignored after a country change; a region's own name wins |

Each has a browser test that failed on the code before. Also: "This is required."
no longer shows when the on-screen keyboard leaves and re-enters a box just tapped.

## Third look (2026-12-31): small faults left

A second independent review found the nine findings above fixed, and these:

| Finding | Done |
|---|---|
| "Hessen is not in our list for Germany" after typing the region by hand | The last region list is kept. A listed region the town is not in gets the note at the town ("Nuremberg is not in our list for Hessen"); another name of the town's region gets none; without a list there is no note |
| "Use the account's value" emptied a region that is not in the list | The value is added as a row, then chosen |
| A note stayed after a found address changed the text | A found address and the account's value clear the notes and compare again |
| "Not in the list: type it" opened an empty box | The box has the text from before, also when the row was reached by key |
| One test covered two things | Split: a postcode no country knows; a region typed by hand. New: a postcode note after a country change |

Also: a listed region typed by hand now gets its note when the country changes, as a
picked one does. Each fix has a browser test that failed before. The account's value
is tested with the conflict row put into the real page, not with a conflict from the cloud.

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
