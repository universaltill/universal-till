# Review: feat/8212-fiscal-register-reminder (§146a(4) AO registration reminder)

Reviewer: Opus 5.5 (independent of the Dev model, Sonnet), via Skill(reviewer), 2026-12-14.
Scope: `git diff origin/main...HEAD` (two WIP commits, 20 files, +349/-18; manifest.json hash churn skimmed). Issue: ut-docs#8212. Decision: ADR-0241 Amendment 2026-12-14 ("Registration is the shop's duty ... We may remind and help; we never submit it").

## What shipped

- `data.FiscalRegisterDEStore.UnregisteredRegisters`: active registers (`ListRegisters`) that no in-service entry (`DecommissionedOn == nil`) names; a decommissioned-only register counts as unregistered. Read-only, in `internal/data`.
- `pages.fiscalRegisterReminder`: nil unless `fiscalRegisterTileVisible` (the plugin-capability gate the menu tile uses, no country test); a lookup error is logged (`[fiscal] register reminder`) and yields nil, so the page renders without it. Local reads only, works offline, never on the sale path.
- Partial `fiscal_register_reminder.html` (`.pos-notice.info`, `role="status"`, `data-persist`, whitespace-trimmed so `/admin` stays byte-identical to the salon golden when empty). Shown on `/fiscal-register` (per-till "Add entry for this till" prefill button, hidden on a satellite), on the TSE connect page only when the last test is `ok`, and on `/admin` only with the `settings` permission.
- Prefill: a `record-dialog:open` listener (create mode) sets `register_id` from a pending id, before `record-dialog.js` takes its discard-guard snapshot (`show()` dispatches the event synchronously, then snapshots, `record-dialog.js:343-350`), so no false "discard changes?" ask. No strings in the script.
- Three `fiscalregister.reminder.*` keys in `en.json` + `en.meta.json` (`review: legal`, the namespace is legal in `areas.json`). Duty text states the shop's own duty and that "Universal Till does not file it for you"; no compliance claim.
- Help: new section in `web/help/en/fiscal-register.md`, one bullet in `cloud-signing-connect.md`; docs-shots surface/topic hashes updated.

## Findings

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| R1 | Low | `web/ui/pages/fiscal_register.html` prefill script | If the new-entry dialog is already open **with unsaved changes**, `open()` asks to discard asynchronously; `pending` is cleared right after `newBtn.click()`, so after "discard" the form opens without the till chosen. Harmless (the user picks the till); the dialog is focus-trapped, so the case is rare. | Accepted |
| R2 | Nit | same | The dialog's opener is the list's "New" button, so focus returns there on close, not to the reminder's button. | Accepted |
| R3 | Nit | `web/ui/partials/fiscal_register_reminder.html:11` | One inline `style=` on the `<li>`. No CSP is enforced on till pages (only the opt-in report-only `UT_CSP_REPORT_ONLY`, ut-docs#2913 slice 1); it will show as a `style-src-attr` report and should move to a class when that slice enforces. Logical-safe (no left/right). | Accepted |
| R4 | Nit | `en.meta.json` `fiscalregister.reminder.open/.add` | UX F5 suggested `review: standard` for the two button labels; `fiscalregister` is a legal namespace, so `legal` (or a reviewed `review_exception`) is required. Kept `legal`. | Accepted |
| R5 | Nit | `web/help/en/fiscal-register.md` | "for a manager, on the cloud signing connect page": the page is gated on the `settings` permission, not the role name. Matches the wording used elsewhere in help; not worth a docs-shots re-run. | Accepted |

Tester's BOUNCE items were fixed before this review and re-checked here: `TestPageStateNotices_CarryDataPersist_8142` and `TestServiceTemplateReplaysSalonByteIdentical` pass (whole `internal/pages` green); the failed-test connect case, the settings-less `/admin` case and the reminder's own link are now asserted.

No blocker or medium finding. Reviewer made no code edits.

## Verification (reviewer)

- `go build ./...`, `go vet ./internal/pages/ ./internal/data/ ./internal/httpx/`, `gofmt -l internal/`: clean.
- `go test ./internal/pages/ ./internal/data/ ./internal/httpx/ -timeout 40m`: all `ok`.
- Guards exit 0: i18n, i18n-meta, compliance-claims, core-neutral, help-topics, no-showmodal, no-native-confirm, rtl-logical-css, data-access, docs-shots.
- Checklist: raw SQL only in `internal/data` (the test's `UPDATE registers` is in a `_test.go` of `internal/data`); no country code in Go (gate is the plugin capability); no `showModal`/`window.confirm`; template output auto-escaped (`.Name`, `.ID`); nil/empty slice renders nothing; satellite shows the notice without the button; no file writes, no paths.
- TDD re-verified in a throwaway worktree (not the shared checkout), each mutant reverted and the test green again:
  - in-service filter dropped (`if true`) → `TestFiscalRegisterDE_UnregisteredRegisters` fails "decommissioned-only: got [Till B], want both".
  - connect condition `hasLast && ok` → `hasLast` → `TestConnect_ReminderAbsentAfterFailedTest` fails "failed test: reminder must be absent".
  - admin `canPerform(settings)` → `true` → `TestAdminPage_FiscalRegisterReminder` fails "no settings permission: reminder must be absent".
  - satellite prefill forced on → `TestFiscalRegisterPage_ReminderOnReplicaHasNoPrefill` fails "replica must not offer the prefill action".

## Extra verification (Tester and UX)

- Tester (ut-docs temp notes): 13 mutants, 10 killed in round one; the 3 survivors (connect `hasLast`, admin perm, admin link) got tests in the fix round. Driven run on a plain till: `/fiscal-register` and `/admin` 200, no console errors, no horizontal scroll at 1024x600 and 390x844, reminder absent without the plugin. With a seeded DE catalogue the capability gate did not open in the real runtime, so **the positive case (reminder visible) was not seen live and rests on the handler tests**. Not looked at live: the reminder itself, dark theme, RTL, German.
- UX round: F1 layout (one `.notice-text` child, button wraps under the name), F2 prefill moved to `record-dialog:open`, F3 duty wording, F4 per-till `aria-describedby` all applied; F5 kept `legal` (R4). Not checked by UX: kiosk mode, real touch, German overlay.

## Deferred (not findings)

- Check that the TSE serial in the register matches the connected TSE → epic ut-docs#7812 checklist.
- Notice on `/registers` when a till is deactivated (decommission date to report) → epic ut-docs#7812 checklist.

## Verdict

**APPROVE.** Shippable as is; R1-R5 accepted.

Pre-flight: help topics `updated` (fiscal-register, cloud-signing-connect); docs-shots surface/topic hashes `updated` (guard green; no pixel change, the docs-shots till has no provider plugin); `en.json` → `en.meta.json` `updated`; `reference/` page `n/a` (no reference page describes the fiscal register UI; ADR-0241 amendment already records the duty); README `n/a` (no stale text); cloud mirrors `n/a` (no file in `cloud-mirror-files.txt` touched); ADR index `n/a`; follow-ups `deferred → ut-docs#7812`.
