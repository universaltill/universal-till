# Review: optional contact email in the till bug-report panel (ut-docs#7815)

- **Change**:
  - `web/ui/partials/bugreport_contact.html` (new): the field, served by the new `GET /ui/bugreport-contact` in `internal/pages/issue_report_page.go`. It is gated by `issue_reporting` like the chip, and an operator without that permission gets an empty 200. The value is prefilled from `shop.details.email`. The panel loads it once, on first open (`hx-trigger="ut-bugreport-open once from:body"`).
  - `POST /api/issue-reports` validates `contact_email` with `shopdetails.Normalize`. A blank value is fine. An invalid one returns a localized 400 with `X-UT-Field: contact_email`, and nothing is saved.
  - `internal/issuereport/bundle.go`: `SaveInput` / `SaveReport`, plus `Meta.ContactEmail` (`json:"contact_email,omitempty"`). `Save` stays as a wrapper.
  - `internal/cloudsync/issue_reports.go`: sends a `contact_email` multipart part, only when the value is non-empty.
  - `bugreport_panel.html` JS:
    - `var T.contactInvalid`
    - inline error with `aria-invalid` / `aria-describedby`, using `scrollIntoView` so the message is visible in the short panel
    - the draft override (`contact_email` in the sessionStorage meta)
    - Discard and a successful send restore the server prefill
  - `app.css`: `.bugreport-contact`, logical properties only, 16px font, 44px tall (48px in the phone sheet).
  - 3 `en.json` keys plus `en.meta.json`. The hint is the text redrafted by legal (legal record H1).
  - `web/help/en/bug-reporting.md`: new step 3.
  - `demo_mode.go`: `GET /ui/bugreport-contact` is allowed.
  - The 4 byte-identity goldens that embed the panel were refreshed.
  - Tests: Go (`issuereport`, `cloudsync`, `pages`) and e2e (`bugreport-panel.spec.ts`).
- **Author**: Sonnet subagent. **Tester**: subagent. It found D1 (inline error never visible in the short panel) and D2 (`TestDemoRouteClassification` red); both were fixed by Dev. **Reviewer**: Opus reviewer, Sonnet author. One round, on the shared checkout: WIP commit `fa35d9c94` plus the uncommitted D1/D2 fixes.
- **Pre-flight**:
  - help topic → updated (`web/help/en/bug-reporting.md` step 3).
  - `make docs-shots` → n/a: no docs-shots spec renders the bug-report panel, and the topic has no screenshot.
  - en.json / en.meta.json → updated (3 keys, English only, ADR-0160; `guard-i18n-meta.sh` passes).
  - `reference/` → updated in ut-docs (`reference/app-data-inventory.md` 1.4 row D25, plus the legal record `legal-reviews/2026-12-03-bug-report-contact-email-7815.md`).
  - README → n/a (it does not describe the panel's fields).
  - RTL → logical properties only (`guard-rtl-logical-css.sh` passes); the input is `dir="ltr"`.
  - ut-cloud side → reviewed separately (ut-cloud PR #1290).

## Review checks (focus areas)

- **Never logged**:
  - The handler logs no form values. `LocalizedError` only writes the translated key.
  - The upload failure log is `issue report <id> not uploaded: issue-reports upload returned <status>`. It contains no body and no field.
  - The email is never in a URL (it travels as a multipart body part), so request logging cannot see it.
  - It never reaches `logging.Recent()`, so it never reaches the attached logs either.
- **Never in `issue_reports_sent`**: `TestUploadIssueReport_SentRecordHasNoContactEmail` checks the stored row and that the bundle (with its `meta.json`) is discarded after upload.
- **Never on `/my-reports`**: `my_reports_page.go` builds `myReportRow` field by field from the sent rows and the pending `Meta` (ID, Note, CreatedAt, media flags). No other code path serialises a pending `Meta` (grep `issuereport.Pending()`: only cloudsync and my-reports).
- **Escaping**: the partial renders through `html/template` (`httpx`), and `value="{{ .Email }}"` is in an attribute context. Added `TestBugReportContact_PrefillIsAttributeEscaped`: a stored `"><script>…` stays inside the attribute as `&#34;&gt;&lt;script&gt;…`. It passes as written; this is a pin, not a fix. `T.contactInvalid` is in a JS string context, so it is JS-escaped.
- **Permission gate**: `canPerform(d, r, issueReportingAction)`. With no user and as a cashier, the response is an empty 200 (`TestBugReportContact_EmptyForCashier`; the Tester saw it go red when the gate was reverted).
- **Self-order kiosk**: the panel is not on `/self-order`, and the Tester confirmed the HTML has no `ir-contact`. `issue_report_page.go` registers no self-order route, and `guard-kiosk-engine.sh` passes.
- **Demo mode**: `GET` is allowed and `POST /api/issue-reports` stays denied. I checked the rationale in the code. A demo denial is a text/html 403 fragment, and `app.js`'s global `htmx:beforeSwap` force-swaps any non-document text/html error body into the target (`d.shouldSwap = true`, ~line 2218). A deny would therefore stamp the demo message into `#ir-contact`. The read is local and the data is demo data, so the allow is correct.
  - TDD re-verified inline: with the allow line removed, `TestDemoRouteClassification` fails with `route "GET /ui/bugreport-contact" is on neither demoAllowedRoutes nor demoDeniedRoutes`. With the line restored it passes, and the diff is unchanged.
- **Old bundles**: `TestMeta_OldBundleWithoutContactEmailLoads`. An empty value is omitted from `meta.json` (`omitempty`, `TestSave_WrapperLeavesContactEmailEmpty`), and no part is sent for it (`TestUploadIssueReport_OmitsEmptyContactEmail`). An old cloud therefore sees the same request as before.
- **JS i18n**: no hardcoded strings. The error text comes from `var T.contactInvalid`, and `guard-i18n.sh` passes.
- **Modals / confirm**: no `showModal` and no native confirm; the guards pass.
- **CSS**:
  - `.field-error-msg` sets no `display`, so `hidden` hides the error.
  - The red border is extra on top of the text, so colour is not the only signal.
  - The 16px font avoids iOS zoom.
- **e2e assertion quality**:
  - The new case sets 1024x600 and asserts that the error's bounding box lies inside the panel's box. A plain `toBeVisible()` misses clipping by the scrolling panel. Dev verified the case red with the D1 fix reverted and green with it.
  - It also asserts `aria-invalid`, focus, that the note survives, that the error clears on input, and that a blank field sends.
  - It does not assert that the request lacks the part; Go covers that.
- **Help vs hint**: step 3 says the field starts with the Shop details email, can be cleared, and "is kept only with the report and is not posted in the public issue". That matches the hint ("only with the report"), inventory D25 ("never in the public GitHub issue") and the cloud design. The help text makes no per-report deletion promise, which is consistent with legal H1.
- **Fixed dates**: the only literal date is `2026-01-01` in an old-bundle fixture, which is outside the 60-day window (`guard-fixed-dates.sh` passes).

## Findings

| # | Severity | Finding | Resolution |
|---|---|---|---|
| R1 | Medium (owner/legal decision) | Legal record M1 accepts the prefill **on condition** that "the field must be in view before Send". The Tester measured the panel at 1024x600 (about 204px) and at 1280x800 (about 214px): the field sits below the panel's scroll line, one scroll down. An operator can therefore press Send and submit the prefilled shop email without the field ever having been on screen. Moving it above Send would push Send out of the measured one-press band (panel comment, independent review 2026-08-06), so this is a design trade-off, not a code bug. | **Accepted by the orchestrator (2026-12-03).** The card is the owner's explicit ask ("email present -> prefilled"), and the legal record's own Q2 recommends keeping the prefill. The field is never collapsed and is one short scroll inside the open panel, directly under Send. The address is the shop's own business contact, sent only to us, sealed, and never published. M1 is read as "never hidden in a collapsed section", and the legal record is amended to match. Owner Q2 on ut-docs#7815 can switch to opt-in prefill (prefill only while sharing is ticked) at any time. |
| R2 | Low | The draft meta (sessionStorage, tab-scoped) now holds an operator-typed address. Neither logout nor a user switch clears the draft, so on a single-tab till that stays open for days, the next manager who opens the panel sees the previous operator's typed address (or cleared field) instead of the prefill. The typed note already behaves this way. The address is visible and editable, never sent unseen beyond R1. | Accepted for this card. Deferred: ut-docs#7831. |
| R3 | Info | On an invalid address, `#ir-status` shows the generic "Couldn't save the report — try again." The specific reason is under the field and is now in view (D1). | Accepted (UX spec: the reason stays under the field). |
| R4 | Info | The XSS escape of the prefill was not pinned by a test. | Pinned: `TestBugReportContact_PrefillIsAttributeEscaped` (test only). |

No code defect found beyond the Tester's D1/D2, which are fixed and verified.

## Tester results (summary)

- Go: targeted packages green. Handler, cloudsync and gate tests were TDD re-verified by the Tester (reverted → red → restored).
- e2e: `bugreport-panel.spec.ts` 18/18, and the 5 related panel/OSK/phone specs 74/74.
- Driven run, UX §7 gate:
  - 1024x600: PASS. Send is in the first view; the field is one panel scroll away (see R1).
  - 360x740 phone sheet: PASS (326px wide, 48px tall, 17px font, no horizontal scroll).
  - 1280x800: PARTIAL. The controls fit the card but need a scroll; the error was invisible before D1.
  - No focus on open, prefill/clear/Discard/Send restore, blank/invalid/corrected and the server-400 path: PASS.
  - Offline: PASS. The pending `meta.json` holds the address, and the prefill is a local read.
  - Accessibility: PASS (label `for`, describedby, Tab order). The focus ring was checked in the light theme only; dark was not exercised.
  - fa RTL: PASS.
  - Permission and self-order: PASS.
- **Emulated only / not checked**:
  - OSK on/off was checked with Chromium touch emulation (`inputmode="none"` live on the swapped-in field, `@` reachable). It was **not** checked on real touch hardware or a kiosk Pi.
  - The de locale was not checked, because there is no local de pack.
  - The dark-theme focus ring was not checked.
  - The cashier gate was checked in Go only, not in a browser.

## Commands and results (reviewer, after the D1/D2 fixes)

- `gofmt -l .`: no output.
- `go build ./...`: ok.
- `golangci-lint run ./...`: 0 issues.
- `go test -count=1 ./internal/issuereport/... ./internal/cloudsync/... ./internal/shopdetails/...`: ok.
- `go test -count=1 -run 'TestBugReportContact|TestIssueReportAPI_.*Contact|TestBugReportPanel_Contact|TestDemoRouteClassification' ./internal/pages/`: ok.
- `go test -count=1 -timeout 30m ./internal/pages/`: ok (434.7s, includes the new escape test, the demo classification and the refreshed goldens).
- Guards, all rc=0: `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-rtl-logical-css.sh`, `guard-no-showmodal.sh`, `guard-help-topics.sh`, `guard-fixed-dates.sh`, `guard-data-access.sh`, `guard-kiosk-engine.sh`, `guard-no-native-confirm.sh`.
- The e2e was not re-run by the reviewer. The Dev fix run had the full spec at 18/18, and D1's geometric assertion was red without the fix.

## Verdict

Code: **approve**. It is ready to squash and commit; the full `internal/pages` run is green. R1 was accepted by the orchestrator (see the table), with owner Q2 still open on ut-docs#7815. Deferred: R2 → ut-docs#7831.
