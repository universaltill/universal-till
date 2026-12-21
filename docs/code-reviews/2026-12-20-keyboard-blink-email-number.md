# Review record: keyboard blinks on every key in email and number fields (2026-12-20)

Owner report: on the Android tablet, every key tapped in the Cloud page email field made the
Android keyboard appear and disappear again.

## Evidence (measured, not guessed)
- Tablet (Android, Gboard), logcat `ImeTracker`, taps on our on-screen keyboard:
  plain text field: 0 show requests; email field: one `SHOW_SOFT_INPUT` request per key, hidden again
  by the host about 80 ms later; number field (sale quantity): one per key.
- Emulator control (build without the fix), same four taps in the setup wizard shop-email field: 4 show
  requests and Gboard `onStartInputView` with `WebEmailAddress` each time. With the fix: 0, field typed.
  Number field (sale quantity) with the fix: 3 taps, 0 requests, value correct.

## Cause
osk.js edits `type=email` and `type=number` fields with `value += text` (no selection API). On Android a
script write to the value of a focused email/number field restarts the input connection, so the WebView asks
for the system keyboard on each key.

## Change
`web/public/osk.js`: `guardField` turns an OSK-driven email/number field into `type="text"` before first
focus (real type kept in `data-osk-type`, read through `kindOf`), with autocapitalize/autocorrect/spellcheck
off for email. Every field now takes the `setRangeText` path; a converted number field gets its caret at the end when the keyboard opens for it (first key appends, as before); a re-tap on the open field places the caret (independent review S5, below).
Only runs when the on-screen keyboard is enabled (system keyboard shops are untouched). The server still
validates addresses and numbers.

## Tests
- New `e2e/tests/osk-email-number-as-text-keyboard-blink-1220.spec.ts` (fails without the fix, passes with it).
- 151 existing OSK-related Playwright specs pass (osk*, index-keyboard, deposit-refund*, dialogs-*,
  compact-tender, card-reader-picker, shifts/tips/decimal specs).

## Not verified
- iOS Safari / webkit specs and the German locale audit (left to CI).
- Other pages that read a field's `.type === 'number'` in page scripts (searched web/public: none found).
- The owner's own tablet was not reinstalled with this build.

## Independent review 1220 (Fable), should-fix items (2026-12-20)
Record: `temp/fable-review-1220/universal-till-integ.md` (local). Each fix has a red test committed first (commit "test: red tests for the 1220 review's seven should-fix items", observed failures in its message).
- S1 claim-email lock on error answers: the server sets `X-UT-Claim-Sent: 1` on the sent answer only; app.js locks on that header alone.
- S2 24 h grace lost on restart: first-seen time persisted in settings (`cloudsync.image_wait.<directive id>`, per-till prefix, no migration); marks of withdrawn directives dropped after 7 days.
- S3 English literal in osk.js: `osk.invalid_email` / `osk.invalid_number` via `<body data-osk-invalid-*>` (base, login, setup). guard-i18n now checks prose literals passed to `setCustomValidity(`; it found one more (inventory.html item picker), now `inventory.pick_item_from_list`.
- S4 `.cloud-email input[type=email]`: also matches `[data-osk-type="email"]`. Other type-keyed selectors (app.css 1598, 6041, 6116, 6969) also list `type="text"`, so they still match a converted field.
- S5 caret: see above.
- S6 TillWebView: decisions moved to `SystemKeyboardBlock` (JVM-tested); MainActivity's stale "deliberately NOT onCreateInputConnection = null" comment corrected. Still unverified on hardware: commitText-based scanners/input services and dead-key composition while blocked.
- S7 Plugin Store: installed, downloaded or installing listings always show; `all_countries=1` is carried to the detail page and its back link.
