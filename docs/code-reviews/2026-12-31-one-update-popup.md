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

## Independent review, 2026-12-31, `7234b719ff610dbf2b07ec7e7dc6b91f0a34463b`: changes needed

A real update from 1.0.0 to 1.1.0 ran through the popup: footer press, download,
reload in the middle, swap, restart, "Updated". 24 popup browser tests and the
targeted Go tests pass; `guard-docs-shots` is red (pictures to retake).
Unchanged: PIN and role rules of the start routes, the night update, store builds
never download our installer. Not checked: real devices, German text.

Each fix below had a test that failed first.

| Finding | State |
|---|---|
| 1. `/api/power/update-status` did not say why an install waits: up to 12 minutes without a button | Fixed: it sends `waiting`, the popup offers Close |
| 2. An additional till level with its main till was offered the newest release (older fault) | Fixed: "update the main till first"; `/api/update/apply` and `/api/update/android-install` refuse it too |
| 3. The no-answer limit counted polls, about 46 minutes when the server hangs | Fixed: 3 minutes by the clock, 60 seconds for the start request, 3 minutes for a silent Android shell |
| 4. "Then try again" although the install goes on by itself | Fixed: its own sentence; manual corrected |
| 5. Android: the 12-second timer said "Nothing was changed" and dropped the "Updated" message | Fixed: softer text, the run is kept |
| 6. A restart that never happened blocked 3 minutes per press | Fixed: the pending restart is said first |
| 7. "Already up to date" after the old version came back | Fixed: says which version still runs |
| 8. A doubled block in `setupUnavailableHTML`; no test for the 12-second timer | Fixed |
| 8. `guard-docs-shots` red | Pictures are retaken once, in the release branch |

### Added after the review: "Stop, update later"

Shown only while the update downloads.

- **Computers, main and additional tills: a real stop.** The install asks its idle
  rule before it changes a file. Stop and that first "yes" are decided under one
  lock (`updateStopper`), so an update is either stopped or installed. After the
  "yes" the route answers 409.
- **Android: the till refuses the install, the file may finish downloading.** The
  shell has no way to end its download, and Android 12 and later may install
  without asking. The shell asks the till right before it installs; after a stop
  the answer is no until somebody presses "Update now" again. The night update has
  its own rule and still runs.
- An additional till that was stopped does not start again by itself before it
  restarts, the next night, or a press.
- Anyone signed in at the till may stop; a kiosk or a board may not.

The new `update.box.*` texts are English only here; German and the other languages
come through Weblate, as the repo's rule says.
