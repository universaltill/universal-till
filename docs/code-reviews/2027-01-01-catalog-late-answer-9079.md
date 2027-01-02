# The editor never shows another item's variants (ut-docs#9079)

Date: 2027-01-01. Status: written by the author (Claude Opus 5.6), independently reviewed: **ship**, as of
`175b2d139` (round 2, at the end).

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
- If the first item is open again, a save's late answer goes into the panel that is there now (see the end).

## Tests

`e2e/tests/catalog-late-answer-9079.spec.ts` and one test in `allergens-save-together-8365.spec.ts`. All were
red before the change, except the barcode test, which guards that the card is still refreshed.

## Not covered

- Late answers of the item form itself, the item's picture and the label picker; they do not use these panels.
- A late answer of a modifier change or of the gallery goes through the same listener but has no test.

## Independent review of `36081dfe1` (and `58593ef48`)

By an agent that did not write it. **Verdict: fix first.** The listener works for the switch inside the
editor. Its step for "the same item was opened again" (`catalog.html:1743`) looks for the panel on the page
that is there now, and that is wrong in three cases. Before this commit all three were right.

1. **High: another item's variants again, after leaving the page.** Save a price in a variant row, close, go
   to More, then Items, open another item. When the save is answered, the first item's rows stand under the
   second item's name. The old editor is no longer in the page, but its hidden item field still holds the
   first item, so the check passes. Shown with a held answer.
2. **Medium: an older answer covers a newer one.** Two fast saves in two rows, answered in the other order:
   the second row shows its old price after a good save. Saving that row again would bring the old price
   back.
3. **Medium: typed text is lost.** Save, close and open the same item at once. The save's answer draws the
   rows; what is typed then is gone when the slower load arrives.

   One fix for all three: redirect the answer only when this editor is still in the page, the request is a
   save, and no later save has been shown. Tried in a scratch copy: all three cases and the tests of both
   cards pass.
4. **High: a Go test is red.** `TestItemsRail_SwitchOffIsByteIdenticalToMain` compares the whole Items page
   with a stored copy. It passes with the page from before both cards, and fails now. It is red since the
   first commit of ut-docs#9078 already; the reviews of that card did not run it. The stored copies in
   `internal/pages/testdata/items_demotion_off` must be made again on purpose, after the fixes, with a dated
   line in the test's comment as for the earlier times.

Checked and right:

- Two fast saves answered in order now show both prices. Before, the second answer was dropped.
- No false "may not be saved": same item opened again, item saved meanwhile, new item started meanwhile.
  The message needs an error status or no answer at all.
- Emptying the old rows loses nothing that was kept before: the load replaced them anyway.
- An allergen save answered after a switch does not show under the other item.
- `58593ef48`: the missing message now comes on all three paths, and the photo lands nowhere.

Read only: main-till lock and join mode (the same forms and addresses, only slower answers), plugin panels
with their own forms. A plugin request whose address has an `item_id` of another item would be dropped; no
panel in this repo does that.

## After the review

- 1 to 3: a late answer goes into the panel that is there now only if this editor is still in the page, the
  request is a save, and no later save was shown. Any other late answer leaves the panel alone. A failed save
  whose page was left shows the page's own alert. One red test for each; "two saves in order" and "refused
  after leaving" were right already and stay as guards.
- 4: the stored copies were made again. Their differences are the lines of the two cards and nothing else.
- Left as it is: a save and a load of the same item, where the save is answered last, still draws the rows
  again. On a slow main till the load can be older than the save, so the save must win.

## Independent review, round 2: `175b2d139`

**Verdict: ship.** All four findings are fixed. The failing cases of the review were run again: leaving the
page and coming back (saved and refused), two saves answered in either order, the same item opened again
with the save or the load first. All pass, with the author's late-answer and allergens specs. The Items page
test passes. Run on the branch after main was merged in (`117322087`); the merge itself was not reviewed.

The two limits that are left do not block. One card for both is enough.

1. **Low: same item opened again, the save answered after the load.** The rows are drawn again, and what was
   typed in between is lost. It needs a save slower than close, open, load and typing together. The other
   choice, leaving the load's rows, could show the old price after a good save, and the next save of that
   row would write it back. Losing visible typing is the smaller harm.
2. **Low: two saves in two rows, handled by the till in the other order.** The last answer can show the first
   row's old price. Both prices are stored right, and opening the item again shows them. Before these cards
   it could happen too. Read in the code, not shown.

A way out for both, for the card: after a late save, load the rows once more, and only when nothing typed is
waiting in them.
