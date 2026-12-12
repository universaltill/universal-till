# Review: shift skim, payout and Pfandrückgabe take a bound single-use approval (ut-docs#7141)

Date: 2026-12-12. Lane `lane:cloud-41`. Built by Sonnet 5.5; reviewed by Opus 5.5 (different model); Tester Opus 5.5 (separate agent).

## What shipped
- `POST /api/shifts/close` (with a skim), `POST /api/shifts/adjustment` (payouts / negative adjustments) and
  `POST /api/shifts/pfandrueckgabe` no longer accept a reusable manager PIN typed into an inline field. A session
  without `cash_adjustment` gets the shared elevation prompt; the retry carries a single-use approval from
  `checkOrElevateApproval`, bound to the request fields (close: shift id, closing cash, skim, skim reason, note,
  count protocol; adjustment: shift id, type, amount, reason; Pfand: amount) plus server state (shift register,
  opened_at, open marker; Pfand: resolved register and its open shift).
- JSON callers get the #7140 variant (`writeElevationRefusalJSON`: 403, 429 on lockout).
- **Behaviour change:** Pfandrückgabe now follows `cash_adjustment` like a payout (it called `AuthorizeManager`
  directly before), so a manager no longer types a PIN for it, and the audit row records the blocked cashier.
- Shift and register checks moved above the gate: an unknown/closed shift or an ambiguous register is refused before
  any prompt. Unknown shift on a negative adjustment is now 404 (was 409 from the write path).
- Inline PIN fields removed from `shifts.html` / `menu.html`; 6 `elevation.summary.*` keys (+ meta); 3 orphaned keys
  removed with their baseline lines. Pfand dialog closes after approval (`X-UT-Response: done` + `inline-actions.js`).
- Help: `web/help/en/reports.md`, `users.md`, `menu.md`; docs-shots regenerated. ut-docs: `reference/roles-and-permissions.md`,
  `architecture/pos-auth.md` (ut-docs branch `docs/7141-shift-bound-approval`).

## Findings (review r1)
| ID | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | Medium | `e2e/tests/form-label-layout-300.spec.ts` still expected the Pfand `manager_pin` field (would turn e2e red) | fixed: one field, de substitution updated |
| L1 | Low | `shifts_api.go` close and Pfand form parsing still read `manager_pin` (unused) | fixed: both lines removed |
| L2 | Low | `menu.md` said a wrong PIN keeps the form open; it is the prompt now | fixed |
| L3 | Low | no Go test pins `X-UT-Response: done` on a Pfand success | accepted: the Tester's driven run proved the dialog closes after approval |
| L4 | Low | stale comment about the removed `pfand.modal.manager_pin` field | fixed |

No High. Reviewer confirmed: binding complete; no replay or cross-shift/endpoint reuse; edits refused before the PIN
lookup (lockout counter untouched); no path accepts a PIN without a valid token; money stays integer minor units;
repository pattern, no `showModal`, logical CSS, no MkdirAll/cwd-path issues.

## Verification beyond unit tests
- 21 tests in `internal/pages/shifts_bind_7141_test.go`, each failing against the old code first. Reviewer re-verified
  the TDD claim: swapping the bound gate for `checkOrElevate` fails 8 of them; dropping `current.ID`/`OpenedAt` from the
  Pfand binding fails `TestPfandBind7141_NewShiftSincePromptRefused`. Tester ran 6 mutations; each was caught.
- `go test ./internal/pages/...` full pass (720 s); targeted re-run after the fixes passes.
- Tester driven run (real binary, auth on, cashier without `cash_adjustment`, Chromium): payout and close-with-skim
  go through the prompt with exact amounts; wrong PIN keeps the prompt with "Invalid PIN"; Pfand at 1024×600 and
  360×740 closes and resets after approval; audit rows record actor and blocked actor; prompt is non-modal, status bar
  and Lock reachable at 1024 px. Not looked at: dark theme, RTL, German, /shifts at 360 px, a live JSON flow.
- Guards: i18n, i18n-meta, help-topics, no-showmodal, no-native-confirm, rtl-logical-css, data-access, docs-shots, gofmt.

## Deferred
- ☰ is covered by the shared popup backdrop (app.css), so at 360 px Lock (inside the ☰ drawer) is unreachable while any
  popup is open — pre-existing, shared by every popup; noted on ut-docs#7141 for a follow-up.

Pre-flight: help topic updated (reports, users, menu) + docs-shots regenerated; `reference/` updated (roles-and-permissions, pos-auth);
en.json keys → en.meta.json updated; README n/a (no claim changed); no migration; cloud mirrors n/a (no listed file touched).

Verdict: ship.

## Addendum — CI fix (routine `:41`, PR-SWEEP, 2026-12-12)
- `playwright (default-2)`: `dialogs-osk-field-clearance-5334` T2 failed because the Pfand dialog, without its PIN row,
  no longer overflows with the OSK open. T2 now inserts a spacer before the sticky `.modifier-actions` row to put
  content under it. The cue CSS under test is unchanged, and the `scrollHeight > clientHeight` assertion is kept.
  Independent review (Sonnet): approve. The dialog is still the scroller, the row stays sticky inside it, and
  `scroll(nearest block)` still targets the dialog. Nit accepted: the spacer is sized at `clientHeight`.
- `money-comma-2925` and `join-scan-qr-3428` were flaky in CI, not failing. Both pass locally on the branch.
- `playwright (fixed-server)`: `login.spec.ts:845` (setup-wizard busy state) also flakes on `main`. It failed
  1 of 6 runs at `origin/main`. This PR doesn't touch it.
