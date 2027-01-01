# Variant picture: Take a Photo and Choose File (ut-docs#9078)

Independent review of `aef9cbba7` (this commit only, base `5f9a8c6e4`), by an agent that did not write it.

**Verdict: fix first.** A variant's photo can land on another variant in two ordinary sequences. Both
fixes are small. No photo of a variant landed on the item, or the other way round.

## Findings

1. **High: with the live preview open for one variant, the next variant's button does nothing, and the
   photo goes to the first.** `catalog.html:1968`, desktop and on-reader app. Press Take a Photo on
   Large, then on Small, then Capture: the photo is for Large. The preview does not say whose photo it
   takes. Without the Remove background offer it is saved at once, over Large's picture; with the offer,
   only the small name above it shows the mistake. A slow camera start makes it likelier, because the
   second press comes before the preview. Fix: a press on another row makes that row the owner, and the
   preview shows the variant's name.
2. **High: Retake can change the variant.** `catalog.html:2099` and `:2112`. Retake uses the last button
   pressed, not the variant in the offer. Take a photo for Large, press Small's camera, cancel it; the
   offer still says Large. Retake then takes the photo for Small. After finding 1 it goes wrong the same
   way. Fix: remember variant and source when the photo is put into the row (`setVariantPhoto`).
3. **Low: the owner is read too late.** `catalog.html:2006` reads `photoVariant` after the picture is
   encoded. Capture, Cancel and another row's button inside that moment give the photo to the other row.
   Shown only with encoding delayed to 0.7 s. Fix: read it before `toBlob`, as the camera input does.
4. **Low, older: a camera that starts late is not stopped.** Leave the tab or close the editor before the
   camera answers, and it starts anyway, unseen. The item had this already. New: if another item is
   opened by then, the preview waits in its Variants tab, and a photo taken there is dropped without a
   word (`catalog.html:2088`; read in the code).

The tests do not cover 1 and 2: each uses one row, or presses one row only.

## The author's remark on the item's Choose File

True. An 8-megapixel file under 1.5 MB is refused with 400. It is older than this commit. The fix is two
small edits in one listener (`catalog.html:2156` and `:2158`): drop the size condition and call
`shrinkPhoto(f, true)`. With them the same file is saved (200) and the item's camera and picture tests
pass. Worth doing here, with that test. Each pick is then decoded first, so the listener should drop the
result if another item was opened meanwhile; today only big files have that gap.

## Checked and right

- Rows replaced by htmx while the preview is open: the photo still reaches its variant, also one that was
  switched off meanwhile.
- After a cancelled variant photo the item's camera gives the item its photo. Leaving the tab closes an
  open preview.
- A new photo on another row drops the undecided one of the first row.
- Main-till lock and demo mode: the form and its address did not change; the Go tests pass.
- On-reader app: preview, as for the item.
- 360 px and 1280 px in English, Persian and German: no page overflow, buttons 46 px and not covered.
- Keyboard: Enter opens the preview, focus goes to Capture, Cancel brings it back. Each button's name
  holds the variant's name.

## Run

In a scratch copy: the commit's spec, the item camera specs (Android, iOS, viewfinder), the built-in
background removal and the item picture specs, all green. Eight tests of the review: 1, 2, 3 and the
author's remark failed as described. With a trial fix for all four, all 52 tests passed.
Go tests for variants, images, lock, demo mode and the offer; guards for texts, inline handlers and help.

Not checked: a real camera on any device. `guard-docs-shots` was left out on request.
