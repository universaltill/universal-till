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
off for email. Every field now takes the `setRangeText` path; converted fields keep append-at-end behaviour.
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
