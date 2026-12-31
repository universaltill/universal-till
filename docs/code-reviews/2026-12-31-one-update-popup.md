# One update popup (owner order 2026-12-31)

One press on anything that offers an update opens the same small popup. It asks,
then shows how far the update is and blocks the page until the new version
answers.

## Decisions

- `GET /api/update/offer` is the one place that says what this till can do, for
  this person. It adds no rule: role, PIN, "may the till go down now" and the
  version an additional till takes stay with the routes that start the update.
- This replaces "Keep selling" (owner, 2026-12-29): from "Update now" on, the page
  is inert, the status bar included. Only when an order or a payment came first
  and holds the install does the popup offer Close, else it could never finish.
- The popup's apply uses `selfupdate.Attended`: no internet is said within
  seconds, not after ten minutes. The nightly update is unchanged.
- First setup answers at once and is followed on `GET /api/setup/update-status`
  (same first-boot-only window as the other two routes).
- The PIN is never kept; a started run (version, route, time) is, for 30 minutes,
  so a reload or the relaunched app shows it again.
- Store builds: the popup leads to the store. Google Play's in-app update API is
  not used yet: it needs a proprietary library and a Play test track to prove.

## Checked

- Focus rests on "Not now", so a scanner's Enter cannot start an update.
- A cashier gets no button (as before); a wrong PIN is said in the popup.
- A sale, order, payment, refund page, shift close, end of day or signing check
  refuses before the start; the install itself waits for the same things.
- No money or fiscal code touched.

## Found while testing

- Closed and opened again at once, the popup stayed on "Please wait…": the late
  `close` event dropped the new answer. Fixed, with a test that failed first.

## Open

- The manual's pictures must be retaken on the Linux reference machine
  (`make docs-shots`): the harness refuses macOS fonts. Until then
  `guard-docs-shots` is red.
