# The editor never shows another item's variants (ut-docs#9079)

Date: 2027-01-01. Status: written by the author (Claude Opus 5.6), not independently reviewed yet.

## The fault

Save in a variant row, close, open another item at once: the answer of the save replaced the panel, so the
first item's rows stood under the second item's name. Slow loads did the same. A save that failed after the
switch was lost without a word, because its form was no longer in the page and its events went nowhere.

## The fix: one place

One `htmx:beforeRequest` listener on the editor (`catalog.html`, `ITEM_PANELS`) covers variants, modifiers,
plugin panels, allergens and the gallery. A request remembers its item. If another item is open at the
answer:

- the panel is not swapped; the item's card, sent out of band, still is;
- a failed save (refused, HTML error, no network, timeout) is reported with the item's name, and by the
  page's own alert too when the editor is closed.

Requests are not aborted: a save must reach the server, and an abort would leave its result unknown.

Also changed:

- The variants panel is emptied at the switch, like the modifiers, so nothing can be entered in old rows.
- Plugin panels, allergens, gallery and the reset after a delete load from their own element. htmx keeps one
  waiting request per source, so the allergens could push out the second item's variants.
- If the first item is open again, its late answer goes into the panel that is there now.

## Tests

`e2e/tests/catalog-late-answer-9079.spec.ts` and one test in `allergens-save-together-8365.spec.ts`. All were
red before the change, except the barcode test, which guards that the card is still refreshed.

## Not covered

- Late answers of the item form itself, the item's picture and the label picker; they do not use these panels.
- A late answer of a modifier change or of the gallery goes through the same listener but has no test.
