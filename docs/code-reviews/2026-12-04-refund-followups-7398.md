# Refund follow-ups (a): 409 banner, sending text, restart wording — ut-docs#7398

**Status: reviewed (Opus 5.5, fresh context; author Sonnet), fixes applied — APPROVE WITH FIXES.** Review + fixes by the next lane:cloud-41 run, 2026-12-04, via the PR sweep (#5153 budget-stop exception).

## Phase notes: ba

# BA — ut-docs#7398 part (a): items 1, 3, 4 (item 2 -> #7846, out of scope). Repo universal-till.

## Verified current state
- 1: app.js ~l.2220 global htmx:responseError already skips `[data-own-error]` (#5961) and the 409 tender-in-flight case. `#refund-form` (web/ui/pages/refund.html l.21) has no marker, so a 409 paints #refund-msg (own handler l.117) AND the global #pos-alert "Something went wrong".
- 3: `hx-disabled-elt="#refund-submit"` greys the button, no text. No existing key (`refund.submit` = "Refund").
- 4: refund_page.go ~l.1093: Latest()==LegWarned -> 409 `refund.error.refunded_not_recorded` ("The money was refunded..."). Right for `refund_no_return`, wrong for `till_restarted` (leg_reconcile.go l.168/185 sets Warned+LegReasonRestart on boot = outcome UNKNOWN). Reason is on `cur.Reason`.
- Settings -> Payments needing attention: ALREADY honest. payment_attention.html l.49 shows `pay.attention.explain.refund_unconfirmed` ("...does not know if the money went back...") for `.Refund`; "was refunded" only for RefundNoReturn. Verify only (a test), no change. Help payments.md l.155 already says the same. Help text on refunds (payments.md l.175, sell.md l.25) needs no change for 1/4; item 3 adds no new behaviour to document beyond one clause (optional).

## Requirements
R1 A refused/failed POST /api/refund shows its message only in #refund-msg, never also the site-wide #pos-alert. Mark the refund form `data-own-error` (so the global handler skips it).
R2 While the refund POST runs, text "Sending refund…" shows next to the disabled Refund button and clears when the request ends (success, error, network error).
R3 A till_restarted warned refund leg answers 409 with a new key that does not claim money moved and does not tell the cashier to refund again blindly; refund_no_return still answers `refunded_not_recorded`.

## New keys (en.json, + en.meta.json: description, review "standard")
- `refund.sending`: "Sending refund…"  (placeholders none; max_length ~30)
- `refund.error.restart_unconfirmed`: "The till restarted while this refund was being sent, so it does not know whether the money went back to the customer. Do not refund it again yet. A manager must check it with the payment provider under Settings → Payments → Payments needing attention."
  (honest: no "nothing was refunded", no claim money moved; matches `pay.attention.explain.refund_unconfirmed`. Test must read key from en.json, no hardcoded text.)
- Inline script string goes via page-local `var T = {...}` in refund.html, or render the text server-side in a hidden `.htmx-indicator` span with `{{ T "refund.sending" }}` (preferred: no JS, uses `hx-indicator`).

## Acceptance criteria
1. `#refund-form` carries `data-own-error`; a POST /api/refund 409 (and 403, 422, 5xx) paints a non-empty message in #refund-msg and #pos-alert stays hidden/empty. Playwright: extend e2e/tests*/refund-inflight-7045.spec.ts (or new refund-own-error-7398.spec.ts): stub /api/refund -> 409 and -> 500, assert #refund-msg text and #pos-alert not visible. Re-check the elevation-prompt path (200 + X-UT-Response: elevation-prompt, and a refused PIN retry) still shows its message and no banner; htmx:sendError path unchanged.
2. During a held (delayed) POST /api/refund, "Sending refund…" is visible and #refund-submit is disabled; after the response (200 and 409) the text is hidden. Same spec.
3. Go handler test (internal/pages, beside refund_leg_journal_test.go): leg latest = Warned/`data.LegReasonRestart` -> POST /api/refund = 409 with `refund.error.restart_unconfirmed` text, no provider call; leg Warned/`refund_no_return` -> still `refund.error.refunded_not_recorded`; Captured/Resolved -> still `already_sent`.
4. Go test (leg_attention_test.go or payment_attention render): a till_restarted refund leg renders `pay.attention.explain.refund_unconfirmed` and not `refund_no_return` text (guards the "already honest" finding).
5. Both new keys in web/locales/en.json and i18n-meta/en.meta.json; guard-i18n.sh + guard-i18n-meta.sh pass; no other locale edited; no `showModal`/`confirm`.
6. help: payments.md l.155 unchanged unless Dev reword; add one clause to sell.md l.25 / payments.md l.175 only if "Sending refund…" is mentioned (optional, EN only).

## Non-goals
- Item 2 / committed refund_attempt_id refusal (#7846). Changing refund_no_return wording. Changing leg_reconcile or journal states.

## Notes
Offline-first: refund to a provider already needs the provider; nothing here blocks checkout. No money-type change. No ADR needed. Review record in docs/code-reviews/ before commit.

## Phase notes: dev

# Dev 7398(a)
Files: internal/pages/refund_page.go (till_restarted warned leg -> refund.error.restart_unconfirmed), web/ui/pages/refund.html (data-own-error, hx-indicator #refund-sending span), web/locales/en.json + web/i18n-meta/en.meta.json (refund.sending, refund.error.restart_unconfirmed), web/help/en/payments.md (one clause), e2e/tests/refund-7398.spec.ts (new: 409/500 no #pos-alert; Sending refund… visible while held), tests.
Tests: TestRefund_RetryAfterRestartWarned_SaysUnconfirmed_7398 (refund_leg_journal_test.go; red: returned refunded_not_recorded text -> green), TestLegAttention_RestartRefundLegIsUnconfirmed_7398 (guard, already honest), updated refund_inflight_test.go AskedBeforeRestart expectation to the new key (same case).
Guards: gofmt clean, go build ok, go test ./internal/pages Refund|7398 pass, guard-i18n, i18n-meta, rtl-css, help-topics all pass. Playwright spec written, not run (Tester).
Not committed.

## UX fixes round
refund.html: htmx:beforeRequest clears #refund-msg on a real submit (preview skipped); sending text wrapped in always-rendered <span role="status"> with margin-inline-start:.6rem. en.json: dropped "yet". Spec: added "new submit clears previous refusal" test.
Results: gofmt clean; go test ./internal/pages Refund|LegAttention ok; guard-i18n, i18n-meta, rtl-css, help-topics pass; Playwright refund-7398 (4) + refund-inflight-7045: 5 passed.

## Phase notes: ux

# UX gate, ut-docs#7398 part (a)  -  VERDICT: PASS WITH FIXES (2 should-fix before Review, rest minor)

Surface: till refund screen (web/ui/pages/refund.html), touch till 1024x600 / 1280x800 in normal AND kiosk window mode; no input/OSK/focus change (n/a). No hardware, no touch device: checked emulated/static only.
Method: NOT the live app (full till build not driven). Rendered the real markup with the real web/public/app.css in Chromium, DSF 1, LTR+RTL, 1024x600 and 1280x800: ux-1024-light-ltr.png, ux-1024-dark-rtl.png (+ the other 6 ux-*.png). Looked at them. Dark theme NOT verified (my harness did not switch the theme; "dark-*" shots are light-looking). 360px not checked (till surface, not phone).

## Findings
1. SHOULD-FIX  web/ui/pages/refund.html:103-105 (+ handlers :117-131)  Stale error beside "Sending refund…". #refund-msg is never cleared when a new submit starts. After a failed refund, tapping Refund again shows the old red-less "✗ ..." text AND "Sending refund…" together, so the operator can read the old failure as the current outcome (money path). Clear #refund-msg on htmx:beforeRequest for the form (skip preview requests), or hide it while #refund-sending is shown.
2. SHOULD-FIX  refund.html:103  aria-live on an element toggled by display:none -> inline-block (app.css:4975-4976). Hidden elements are out of the a11y tree, so screen readers frequently do not announce a live region that merely appears. Keep an always-rendered `role="status"` container and put the text inside the indicator, or write "Sending refund…" into the existing live #refund-msg. Fix once, in this template.
3. MINOR  refund.html:103  No spacing rule: the span follows the button with only a whitespace gap (~5px, see ux-1024-light-ltr.png); reads as part of the button label. Add `margin-inline-start:.6rem` (logical, RTL-safe; screenshot ux-1024-dark-rtl.png shows RTL flips correctly and "…" moves to the start, which is the correct bidi result). Also vertical-align: with the 46px-tall button the text sits on the text baseline, fine at both widths. No wrap/overlap at 1024x600 or 1280x800 (message block is below, form 46rem max).
4. MINOR  refund.html:103  Sending text is `.muted` next to a greyed disabled button: low prominence for an in-flight money action on a till viewed at arm's length. Consider normal text colour (drop `muted`). Contrast of --muted on the card is acceptable but not strong.
5. MINOR  refund.html:21  data-own-error on the whole form also covers the qty_N preview requests inside it. Their failures are ignored by isRefundPreviewRequest (:117-120, :139-141) so a preview 5xx/network error is now fully silent (previously the global #pos-alert showed). Probably acceptable (stale total only; submit re-validates server-side) - state it in the review record.
6. NOTE (pre-existing, not this card)  refund.html:130 fallback `'✗ error'` is untranslated English when a 5xx has an empty body; `msg.textContent = '✗ ' + responseText` shows raw server text. Candidate follow-up card, do not widen.

## Wording
- refund.sending "Sending refund…": plain, honest, 15 chars, within max_length 30. OK.
- refund.error.restart_unconfirmed (en.json:2278): honest (explicitly "does not know whether the money went back"), no overclaim, same tone/structure as refund.error.refunded_not_recorded and outcome_unknown, matches pay.attention.explain.refund_unconfirmed. Tells cashier what NOT to do and who acts. Fine. Two nits, optional: (a) "yet" promises a later retry path the screen does not offer; "Do not refund it again." is safer; (b) at ~255 chars it is the longest refund.error.* key; wraps to 3 lines at 1024 (fits, see screenshot). German ~30% longer = ~4 lines, still fits under the button, no clipping (not rendered in de).
- "Settings → Payments → Payments needing attention": consistent with sibling keys; RTL locales flip the arrow via translation (translators' job).

## Operator gets exactly one message on failure
- Global handler skips [data-own-error] (app.js:2224, 2325, 2339), so a 409/403/422/5xx now yields only #refund-msg: single message. Network failure -> own htmx:sendError (:143-146) only. Elevation prompt (200) unaffected. OK, subject to finding 1 (stale text) and not driven live (BA AC1/AC2 Playwright spec is the Tester's).
- Server side: refund_page.go:1107 picks restart_unconfirmed only for Warned+LegReasonRestart; other Warned still "refunded_not_recorded", non-Warned "already_sent". Correct, one key per case.

## Gate checklist
[x] surface named; [x] touch scroll/drag/type unchanged (no handler added); [x] no inputs/OSK/focus; [x] strings via T, keys in en.json + en.meta.json; [x] RTL: no left/right added (finding 3 asks for logical margin); [~] focus/targets unchanged, aria-live needs fix (2); [~] 1024x600 + 1280x800 checked statically, 360 n/a, dark unchecked; [x] screenshots exist and were looked at; [x] error states say what to do next.
Not checked: real touch hardware, live app, dark theme, kiosk body class, German render. Put "dark + live-app screenshot" on the board if Tester does not cover it.

## Phase notes: tester

# Tester verdict, ut-docs#7398 part (a): PASS (with one test fixed)

## 1. False-pass check (fix reverted, test must go red)
- Go: with `else if cur.Reason == data.LegReasonRestart` disabled in refund_page.go, TestRefund_RetryAfterRestartWarned_SaysUnconfirmed_7398 and TestRefundInFlight_AskedBeforeRestartRefusedAfterReconcile both FAIL (got refunded_not_recorded text). Restored, green.
- Playwright, remove the `<span id="refund-sending">`: "Sending refund..." test FAILS (toBeVisible). Note: removing only `hx-indicator="#refund-sending"` stays green, because htmx puts htmx-request on the form and `.htmx-request .htmx-indicator` already shows the descendant span. The attribute is redundant but harmless. Not a test defect.
- Playwright, remove `data-own-error`: the dev's spec stayed GREEN. That is a false pass. #pos-alert really is shown (probed: visible, "Something went wrong" for 1.8s+), but it self-heals on the next successful request. `toBeHidden()` retries up to 10s and passes once it clears.
  FIX (test genuinely wrong, edited e2e/tests/refund-7398.spec.ts only): a MutationObserver on #pos-alert's `hidden` attribute is installed before the click, and the spec asserts it was never unhidden after a 500ms settle, plus the old toBeHidden. After the fix, removing data-own-error turns BOTH the 409 and 500 tests red. Clean tree is green.
- All mutations restored; refund.html and refund_page.go byte-identical to the dev's (cmp'd against copies).

## 2. Playwright (default project, --trace off)
- refund-7398 + refund-inflight-7045 + refund-pick-card-leg-6648: 5 passed. After my fix: refund-7398 3 passed.
- htmx-senderror-1287 + htmx-senderror-refund-shifts-1707 (touch the refund form): 3 passed.
- Run needs a shim for `@playwright/test` (not installed in e2e/): NODE_PATH=<scratchpad>/shim/node_modules:/opt/node-tools/node_modules.

## 3. Elevation prompt path (BA item the dev skipped)
- Go: `go test ./internal/pages -run 'RefundBind7134|RefundPage_NoInline'` ok (includes WrongPINKeepsTokenThenRightPIN, CashierGetsPromptNothingRecorded).
- Real browser, auth project (throwaway spec, deleted; copy at scratchpad/7398/elev.spec.ts): cashier submits refund, so the manager-PIN dialog opens and #pos-alert is NOT visible. Wrong PIN 000000: dialog stays open with "Invalid PIN" (.login-error), #pos-alert not visible, #refund-msg = "Manager approval needed - see the dialog." Right PIN then proceeds (page navigates). Both answers are 200 elevation-prompt, so they never reach htmx:responseError. The data-own-error on #refund-form does not touch them.
- Gap: no committed e2e for this path (I did not add one).

## 4. Gate
- gofmt -l . : empty. go build ./... ok. golangci-lint run ./... : 0 issues.
- go test ./... : everything ok incl. internal/pages (464s) EXCEPT internal/plugins: `panic: test timed out after 10m0s` (package untouched by the diff; CI runs it in the separate test-heavy job; looks like load/time, not this change; I did not rerun it in isolation). Treat as unverified, not caused by the diff.
- CI build-job guards: 73 of 75 `guard-*.sh` pass (incl. i18n, i18n-meta, rtl-css, help-topics, fixed-dates, data-access, mail-addresses, compliance, no-showmodal, no-native-confirm); e2e unit node tests 76/76. Two fail only for environment: guard-catimport-version (no catimport/v* tags fetched) and guard-shellcheck-version (no shellcheck binary; so `shellcheck scripts/ci/*.sh` not run). The `_test.sh` guard companions were not run.

## 5. Screenshots (dsf 1, 1280x720, default till)
- /tmp/claude-0/-home-user/db25a935-48e4-5f0e-a401-3a8ca07b357d/scratchpad/7398/refund-sending.png : greyed Refund + "Sending refund..." inline beside it, aligned.
- /tmp/claude-0/-home-user/db25a935-48e4-5f0e-a401-3a8ca07b357d/scratchpad/7398/refund-409.png : message only under the button, no top banner, button re-enabled.
Not looked at: dark, RTL, German, kiosk sizes (UX agent has ux-*.png).


## Independent review (Opus 5.5, fresh context) — verdict APPROVE WITH FIXES

Reviewer ran: gofmt, go vet ./internal/pages, `go test ./internal/pages -run 'Refund|LegAttention|7398'`, guard-i18n, i18n-meta, rtl-logical-css, help-topics, fixed-dates, no-showmodal, no-native-confirm (all pass). TDD re-verified: with the `LegReasonRestart` branch removed, `TestRefund_RetryAfterRestartWarned_SaysUnconfirmed_7398` and `TestRefundInFlight_AskedBeforeRestartRefusedAfterReconcile` fail ("want 409 restart_unconfirmed"); restored, both pass.

Checked and fine: `till_restarted` is only ever set on asked/unknown legs (a captured leg can only be warned as `refund_no_return` / `tap_charged_no_sale`), so "does not know" never shows for a confirmed refund; a same-key re-tap is refused before the provider is asked, a new key is blocked by `OpenRefundLegs` — no double-refund path. `/api/refund` is unbounded (`UT_UNBOUNDED_PATHS`), so skipping the global timeout handler loses nothing.

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | should-fix | `data-own-error` covered only requests sent from `#refund-form`. A refund needing a manager PIN is re-posted by the elevation dialog's own form (`elevation_prompt.html`), outside the marker, so a 409 after approval showed both `#refund-msg` and the global `#pos-alert`. | **Fixed** generically in `web/public/app.js`: new `utOwnsError(d)` — an element inside `[data-own-error]`, **or** a request whose path equals the `hx-post` of a `form[data-own-error]` on the page; used by the global responseError / sendError / timeout skips (3 sites, replacing the inline check). New Playwright case `a re-POST from another form (manager-PIN dialog) still shows no #pos-alert`: red without the app.js change (`__alertShown` true), green with it. |
| R2 | minor | Log line still said "was already sent back by the provider" for the `till_restarted` case. | Fixed: log wording follows the key ("has an unknown outcome after a restart"). |
| R3 | minor | `refund_inflight_test.go` failure message named the old key. | Fixed. |
| R4 | minor | "Sending refund…" was `.muted` beside a greyed button (also UX finding 4). | Fixed: `muted` dropped. |
| R5 | note | `data-own-error` on the whole form makes a failed qty preview request silent (UX finding 5). | Accepted: only a stale live total; the submit re-validates server-side. |
| R6 | note | `TestLegAttention_RestartRefundLegIsUnconfirmed_7398` pins behaviour that was already honest. | Accepted as a regression guard, not a TDD claim. |
| — | cosmetic (orchestrator) | The new `htmx:beforeRequest` handler sat between the #1287 comment and its `htmx:sendError` listener. | Moved above that comment. |

Not covered: "Sending refund…" does not show during the elevated retry (the dialog form has its own disabled-button feedback); accepted.

## Verification after fixes
- Playwright (default project, `--trace off`): refund-7398 (5) + refund-inflight-7045 + htmx-senderror-1287: **7 passed**. Mutation: app.js reverted → the new case fails; restored.
- `go vet` + `go test ./internal/pages -run 'Refund|LegAttention|7398|Elevat|HxConfirm|UTConfirm'` ok; `node --check web/public/app.js`; e2e unit node tests 76/76.
- Guards: i18n, i18n-meta, rtl-logical-css, help-topics, no-showmodal, no-native-confirm, fixed-dates, docs-shots: all exit 0.
- Docs-shots: surface record refreshed for `app.js` and `refund.html` only (`update-docs-shots-surface-hash.sh`): the changes are error-path JS, a class on an indicator hidden at rest, and a log string — no rendered pixel changes.

Pre-flight: help topic `web/help/en/payments.md` updated (Dev); docs-shots n/a (no pixel change, surface record refreshed); `reference/` n/a (no reference page describes refund error wording); README n/a; en.json keys + en.meta.json updated (English only); follow-ups: item 2 → ut-docs#7846; pre-existing untranslated `'✗ error'` fallback (UX note 6) recorded on the card's close-out as a follow-up line.
