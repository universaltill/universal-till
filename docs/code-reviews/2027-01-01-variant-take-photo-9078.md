# A variant's picture can be taken with the camera (ut-docs#9078)

Date: 2027-01-01. Status: written by the author (Claude Opus 5.6). Independent review:
`2027-01-01-variant-take-photo.md` (fix first); its findings are fixed, see below.

## What changed

A variant row had one camera icon on a plain file input, so Android opened the gallery, and a full-size
photo was over the server's 6-megapixel limit. It now has two buttons, Take a Photo and Choose File.

- Nothing is copied from the item. The one camera input, the viewfinder, its fallback and `shrinkPhoto` in
  `catalog.html` now know whose photo they take (`photoOwner`). The viewfinder moves into the Variants
  tab while it serves a variant.
- Android app, iPhone and iPad: the system camera. Desktop browser and the on-reader app: the viewfinder,
  the same rule as the item.
- Camera photos are always made small (1024 px long edge). A chosen file is made small only over 1.5 MB or
  6 megapixels, so a small PNG keeps its transparency.
- The row's form still saves. `data-change="request-submit"` is gone from the row's input: it ran before the
  photo was made small. The script submits, or the "Remove background" offer does.
- Retake opens what the photo came from: the camera or the files.
- Picture, camera and file button stand in one column, so the row is as wide as before.

## After the review

- A press on another row takes the preview over, also while the camera starts. The preview names the variant.
- Retake belongs to the photo in the offer: variant and source are kept when the photo is put into the row.
- The owner of a photo is read when it is taken, not when it is ready.
- Each camera start has a number. One that answers after the tab, editor or item was left is stopped.
- A photo that is ready only after another item was opened is not saved, and the editor says so. This also
  holds for the item's own picture, which went to the newly opened item before.
- The item's Choose File makes a photo over 6 megapixels small too, whatever its file size.
- Round 2, leftover 1: a variant's photo asks for the open item too (camera, preview, Choose File), so the
  message also comes while the first item's rows are still there. Three tests, red before.

## Tests

`e2e/tests/variant-take-photo-9078.spec.ts`: the first 11 were red before the button change. Of the 17
added after the review, 15 were red. Two were green already and guard what worked: a small PNG keeps its
transparency, and leaving the editor stops a late camera for the item. The system camera is replaced by a
file handed to the input, the live camera by a canvas stream.

## Not verified

A real camera on an iPhone, iPad or card terminal. On an Android tablet the first version took and saved a
variant's photo (checked by the coordinator); the corrected one was not tried there.
