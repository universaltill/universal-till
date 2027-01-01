# A variant's picture can be taken with the camera (ut-docs#9078)

Date: 2027-01-01. Status: written by the author (Claude Opus 5.6), not independently reviewed yet.

## What changed

A variant row had one camera icon on a plain file input, so Android opened the gallery, and a full-size
photo was over the server's 6-megapixel limit. It now has two buttons, Take a Photo and Choose File.

- Nothing is copied from the item. The one camera input, the viewfinder, its fallback and `shrinkPhoto` in
  `catalog.html` now know whose photo they take (`photoVariant`). The viewfinder moves into the Variants
  tab while it serves a variant.
- Android app, iPhone and iPad: the system camera. Desktop browser and the on-reader app: the viewfinder,
  the same rule as the item.
- Camera photos are always made small (1024 px long edge). A chosen file is made small only over 1.5 MB or
  6 megapixels, so a small PNG keeps its transparency.
- The row's form still saves. `data-change="request-submit"` is gone from the row's input: it ran before the
  photo was made small. The script submits, or the "Remove background" offer does.
- Retake opens what the photo came from: the camera or the files.
- The grid's first column is wider (two 46 px buttons); its horizontal scroll and the fixed Save stay.

## Tests

`e2e/tests/variant-take-photo-9078.spec.ts`: red before the change (11 of 11), green after. The system
camera is replaced by a file handed to the input.

## Not verified

A real camera on a real Android device, iPhone, iPad or card terminal.
