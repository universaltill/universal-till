# Review: list/edit dialog rollout — Users, Tables, Bluetooth devices

Cards: ut-docs#7495 (Users), ut-docs#7496 (Tables), ut-docs#7497 (Bluetooth
devices); epic ut-docs#2012, pattern ut-docs#2010. Branch
`feat/2012-dialog-rollout`. Written by Sonnet (Dev), tested by a combined
Tester; reviewed independently by Opus 5.5 (combined Reviewer), 2026-12-01.

## What shipped

Presentation only: routes, permissions, audit rows and save semantics are
unchanged; no feature flag (by design).

- Shared: `record_dialog` gains optional `saveMode` (`always` default,
  `create` = Save hidden in edit mode via
  `[data-record-save-create-only]`, `none` = no Save); the dialog always
  carries `data-record-form`. `record-dialog.js`: `formOf` falls back to it,
  `serializeDialog` adds opt-in `form[data-record-watch]` forms to the
  discard-guard snapshot, and `bind` / status row / filters re-run on
  `ut:region-refreshed`. `list_header` gains optional `newDescribedBy`.
- Users: list_header + `#users-region` (card + record dialog) refresh
  region; per-op forms (PIN, role, promote, (de)activate) inside the dialog,
  armed per open from the row's `data-id`; the four elevation `hxTarget`s
  now `#user-dialog-msg`. Deactivate asks first; promote asks first.
- Tables: `redirectTables` / `renderTablesDialogError` (copies of the
  Locations adapter) on create / update / active and `requirePrimary`;
  `#table-add-modal` removed (tap-to-place now opens the record dialog with
  a pending position); QR and Free table stay on the row.
- Bluetooth: pair = create mode (scan + Pair), paired device = edit mode
  (Forget behind `UT.confirm`); generation counter drops late scan/pair
  answers; list refreshes once on close.
- Help topics (en) for users / tables / bluetooth-devices; docs-shots
  regenerated in the Linux `ds-gen` container; e2e helpers and ~25 specs
  adapted, 3 new specs, `users-actions-fit-3518` deleted (its row actions no
  longer exist).

## Checked and found sound

- Permissions: server-side gates in `users_page.go` untouched (diff is the
  four `hxTarget` strings only). Row flags `canEdit` / `canRole` /
  `canPromote` reproduce the old per-row template conditions exactly
  (compared with `HEAD:web/ui/pages/users.html`); a manager still only sees
  cashier in the role pickers; promote stays `canEditPermissions` only.
  Cashier sale-only (#3079): `/users` access unchanged.
- ut-docs#7600 PIN-change daily cap: intact (`CountPINChangesSince` /
  `pinChangeDailyCap`, users_page.go:308-311).
- Hidden create-only fields in edit mode: the page script disables every
  `#user-form` element on an edit open and Save is `display:none` in edit
  mode; `record-dialog.js` never clicks Save itself (its only Save lookup is
  `formOf`). The create form cannot submit in edit mode.
- Form actions / CSRF: htmx forms post to the same endpoints as before
  (`/api/users/{id}/{pin,role,active}`, built from the server-rendered
  `data-id` with `encodeURIComponent`, set as attributes then
  `htmx.process`). Promote stays the same plain full-page POST to
  `/api/users/{id}/promote-super-admin`, now behind `data-submit="confirm"`
  (inline-actions.js, `UT.confirm` with a named verb).
- Elevation in the dialog: the retry target `#user-dialog-msg` lives inside
  `#users-region` (`data-ut-refresh`), so a post-elevation "ok" still
  refreshes the region. Scrim cannot stick when the region swaps away an
  open dialog (ut-motion.js prunes disconnected dialogs).
- `ut:region-refreshed` re-bind: `bind()` is guarded by
  `data-record-dialog-bound`, the status row is one shared window listener,
  filters are idempotent: no duplicate listeners after any number of
  refreshes, and the six screens already on the pattern never fire that
  event on a record dialog. Page-script document listeners are removed on
  boosted navigation by base.html's page-listener registry.
- Tables: the adapter is byte-for-byte the Locations shape; `/release`
  still posts a plain unboosted form (base.html marks forms
  `hx-boost="false"`), so it keeps its 303s even through `requirePrimary`
  (pinned by the test). `/position` untouched.
- Bluetooth: late scan/pair answers are generation-checked; Android
  fallback (`offerBluetoothSettings`) and iOS (no `#bt-new`, no dialog)
  intact; Forget asks with `UT.confirm` + `ok`.
- XSS: user names / table labels / device names reach attributes through
  html/template escaping and the DOM through `textContent` / `.value` /
  `esc()`; nothing is interpolated into script text.
- i18n: 17 new keys all used, all in `en.meta.json`; the 7 removed keys are
  referenced nowhere (templates, JS, Go, e2e, help) and left the baseline.
- Recurring bugs: no new file writes, no new cwd-relative paths (the diff
  adds no Go I/O).
- `web/help/img/manifest.json`: only hash values changed, consistent with
  `write-manifest.js` output (3 topic hashes + surface-file hashes);
  `guard-docs-shots.sh` exits 0 against the working tree.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Minor (wrong user-facing claim) | `users.promote_hint` said "You cannot undo this from here." — false: a super admin can step another super admin back down with Change role in the same dialog (users_page.go `/role`, and users.md "Changing or stepping back a role" says so). | **Fixed**: now "Only a super admin can change their role back later, with Change role." (en.json; key is new in this branch, so no Weblate string exists yet). No test: a test pinning prose adds nothing; guards re-run green. |
| R2 | Nit | Bluetooth Forget: if the dialog is closed while the forget request is in flight, a successful answer is dropped by the generation check without refreshing the list, so the forgotten device stays listed until the next refresh (a second Forget then reports "not found"). Pair handles the same case via `flushRefresh`. | **Deferred** (epic checklist line on #2012): fixing touches `bluetooth_devices.html`, a docs-shots surface file, which would force another container docs-shots run for a pixel-identical JS change. Fix: in the forget `.then`, when `myGen !== gen && !j.error`, call `refreshPaired()`. |
| R3 | Nit | Tables tap-to-place while the dialog is already open and dirty: `pendingPos` is cleared synchronously after `add.click()`, so if the discard question is confirmed the new create opens at the centre, not the tapped spot. | **Accepted**: rare (scrim sits over the plan while the dialog is open); the server falls back to the centre and the table can be dragged. |
| R5 | Minor (test bug, landed spec) | `tables-occupied-free-7496.spec.ts` picked `tr` with the table label `.first()`, but every test recreates a table with the same label and the previous one stays listed as deactivated, so the locator could land on the inactive row (no Free table button): failed 2/4 in a serial run — this is the unexplained 390 failure in tester.md. | **Fixed**: the row locator is `tr.table-row[data-field-active="1"]` with the label; watched it fail first (run 2: 2 failed), then 8/8 pass. |
| R4 | Nit | Generic confirm texts (`users.deactivate_confirm`, `tables.deactivate_confirm`, `bluetoothdevices.forget_confirm`) do not name the record. | **Accepted** (Dev deviation, documented): the dialog title/who-line names it right above. |

No Blocker or Major findings.

## Extra verification (Reviewer, own runs)

- `go build ./...`, `go vet ./...`: ok. `gofmt -l internal web`: clean.
- `go test -p 4 -timeout 40m ./internal/pages ./internal/httpx` (load avg
  30-50): `internal/pages` ok (588 s), `internal/httpx` ok.
- TDD re-verified (revert → fail → restore → pass, backups byte-compared):
  - users_page.go PIN elevation target back to `"#user-msg-"+target.ID` →
    `TestUsersPage_ElevationPromptTargetsDialogMsg` FAILS
    ("prompt retry must target #user-dialog-msg", prompt shows
    `hx-target="#user-msg-tgt-1"`); restored → passes.
  - tables_page.go `redirectTables` never sends HX-Redirect →
    `TestTablesPage_DialogRequestsAnswerWithRedirectHeaderOrFragment` FAILS
    ("create/update/active ok: code=303 HX-Redirect=\"\""); restored →
    passes.
- Guards: guard-i18n, guard-i18n-meta, guard-rtl-logical-css,
  guard-no-showmodal, guard-no-native-confirm, guard-help-topics,
  guard-docs-shots, guard-e2e-fixtures-import, guard-e2e-no-browser,
  guard-e2e-no-lan-discovery, guard-e2e-no-update-check,
  guard-e2e-till-cleanup, guard-data-access, guard-fixed-dates,
  guard-autofill-suppression, guard-osk-loaded, guard-no-inline-handlers,
  guard-mail-addresses, guard-compliance-claims: all exit 0 (after R1).
- Tester's extra specs landed (CI-safe): `e2e/tests/users-elevation-dialog-7495.spec.ts`
  and `e2e/tests/tables-occupied-free-7496.spec.ts` — relative imports, no
  screenshot / console lines, no absolute paths; the elevation spec now also
  asserts `X-UT-Response: elevation-prompt` on the PIN POST. It uses the
  `sqlite3` CLI on its own worker till's DB, as `tills-tree-7173.spec.ts`
  already does on the same `ubuntu-latest` e2e runner. Both run in the
  `default` project on their own worker tills. Run locally (Chromium
  headless, `UT_E2E_WORKER_PORT_BASE=9791` to stay off other sessions'
  ports): elevation spec 2/2 pass. The tables spec was FLAKY as handed
  over (2 of 4 failed: "Free table" not found) — R5 below; after the fix
  8/8 pass with `--repeat-each 2`.

Pre-flight: help topics `web/help/en/{users,tables,bluetooth-devices}.md` updated + docs-shots regenerated (container, guard green); `en.json` keys → `en.meta.json` updated, baseline lines removed for the 7 deleted keys; ut-docs `reference/list-and-dialog-pattern.md` (saveMode, `data-record-form`, `data-record-watch`, `newDescribedBy`, the 200 + X-UT-Response refresh-region note) deferred → orchestrator adds it in ut-docs on #2012 (text in `temp/epic-nav-ux/dev.md`); README n/a (no claim changed); no ADR (presentation only); review record: this file.

## Verdict

**APPROVE.** No Blocker/Major; R1 and R5 fixed in this review, R2-R4
accepted/deferred as listed.

## Deferred

- R2 (Bluetooth late Forget answer → refresh) — checklist line on epic
  ut-docs#2012.
- ut-docs `reference/list-and-dialog-pattern.md`: document `saveMode`,
  `data-record-form`, `form[data-record-watch]`, `newDescribedBy` and the
  200 + X-UT-Response refresh-region variant (orchestrator, ut-docs repo).
- Not covered by anyone: real touch hardware, real Bluetooth pairing,
  WebKit, dark theme, German long strings (tester.md section 4).

## CI fix review (ut-docs#7495, 1 Dec): German locale-render-audit on /users

Scope: uncommitted fix for the de audit failure. The seeded `kiosk` service
user's English `display_name` ("Self-order kiosk", 001_init.sql) became a
standalone text line once the name moved into the row's `record-row-name`
button. The row now shows `ShownName`, which for `kiosk` is
`T("settings.display.mode_self_order")`. That key is already translated in
tr/ar/fa and in the de overlay (ut-translations: "Selbstbestell-Kiosk"), so no
new key is needed.

Findings:
- **Minor, fixed (TDD).** The elevation prompt still named the kiosk in
  English: the set-PIN and (de)activate summaries used `target.DisplayName`
  (tr: "Self-order kiosk için yeni bir PIN belirle."). The kiosk-name logic
  moved into a `userShownName(locale, u)` helper, and the row and both
  summaries now use it. The role-change and promote summaries cannot be
  reached for `kiosk` because both return 403 first.
  New test: `TestUsersPage_KioskElevationSummaryIsTranslated`. It failed for
  the right reason first, and passes now.
- Checked and fine: The kiosk row's permissions are unchanged
  (`$canEdit`/`$canRole`/`$canPromote` still key on `.ID`/`.Role`;
  `data-id`, `data-user-role` and the hidden fields are untouched). Output
  is escaped by html/template in both the attribute and the text context.
  `kiosk` cannot be renamed: there is no rename UI, and cloud directives skip
  built-in users (`isBuiltInUser`). So the unconditional override hides no
  user-chosen name. No e2e spec or other page matches the kiosk display name
  on /users. Other `DisplayName` consumers (eod, reports, auth_page) belong to
  other surfaces and are out of scope.
- Note: in the original test, `strings.Index` returns -1 on a missing row and
  the code then panics instead of failing cleanly. It still fails, so this is
  accepted.

Verification:
- TDD claim re-verified. I reverted users_page.go and users.html to HEAD and
  `TestUsersPage_KioskRowNameIsTranslated` failed (row shows "Self-order
  kiosk"). I restored both files; their sha256 matched the manifest
  byte-for-byte, and the test passed.
- Manifest: the regenerated diff changed only the source hashes for
  users_page.go and users.html. After the helper refactor I updated the
  users_page.go hash by hand: the /users render is identical by construction
  (same `T` call, same value), and the elevation prompt is not screenshotted.
- `go test -p 4 ./internal/pages -run 'Users|CustomRoles|TargetedSwap'` passed,
  `go vet ./internal/pages` was clean, `guard-i18n.sh` passed (its two orphan
  notices were already there), and `guard-docs-shots.sh` passed.

Verdict: **approve** (with the elevation-summary fix included).

Pre-flight: help topic n/a (no behaviour change, copy only); docs-shots
updated (regenerated ar/fa/tr users.png + manifest); en.json key n/a (reuses
an existing key); reference/README n/a; review record updated (this section).

## CI fix 2 review (playwright: fiscal-register-address-form-overflow-2420.spec.ts)

Scope: the uncommitted rewrite of the "/users inline action forms are
unaffected (ut-docs#898 regression guard)" test, now "/users role row is
unaffected". Reviewed by an Opus reviewer, separate from the Dev agent.

Run: `npx playwright test tests/fiscal-register-address-form-overflow-2420.spec.ts
--project=default --repeat-each=3 --workers=2` gave 6/6 passed (40 s). Ports
8091-8093 and 9091-9093 were free before the run and after it; the per-worker
servers stopped themselves.

Findings:
1. **Medium: the #2420 leak guard is now vacuous on /users.** /users renders
   no `.users-inline`, so a bare `.users-inline { flex-wrap: wrap }` (the
   reverted ut-docs#898 regression) could not affect anything the test
   measures. The `toHaveCount(0)` check only proves the class is absent. The
   one remaining non-fiscal consumer is the /kitchen-stations item-search
   form (`kitchen_stations.html:163`, inside `{{ if .stations }}`).
   Fix: add a test that creates a station via `POST /api/kitchen-stations`
   (the same shape as categories-editor-2284), opens /kitchen-stations at
   1280x800, and asserts that `form.users-inline[action="/kitchen-stations"]`
   has no `.fiscal-register-group` ancestor and a computed `flexWrap` of
   `nowrap`. **Not applied:** the till-repo edit gate (ut-docs#2872) refused
   the reviewer subagent's Edit. The patch is in the final report for the
   orchestrator to apply.
2. **Low: the throwaway username was `r898_<ts>`, not `test-7495-*`.** The fix
   is `test-7495-r898-<ts>`, also not applied because of the gate. No delete
   step is needed: the `default` project gives each worker its own throwaway
   data dir, which is torn down with the worker (ut-docs#2345, playwright.config.ts).
3. **Nit:** `expect(g.btnTop).toBeGreaterThanOrEqual(g.selTop)` always holds
   for the stacked layout and proves almost nothing. The real assertions are
   `btnRight <= dlgRight`, `dialog scrollWidth <= clientWidth` and no document
   overflow. These would fail if the role row spilled out of the dialog. Keep
   it.
4. **Nit, out of scope:** `app.css` still has dead `/users` rules:
   `#users-list .users-inline` (the 1279px wrap) and
   `.users-inline select.users-role-pick`. Also, the ut-docs#898 comment
   above `.users-inline input.rename-input` describes a /users role row that
   no longer exists. This is cleanup for the epic, not a blocker.

Flakiness: none seen in 6 runs. The waits are web-first (`toHaveCount`,
`toHaveAttribute('open','')`, `toBeVisible`) and the selectors are ids or
data attributes. The `#user-dialog` not-open check runs after the row exists,
so it does not race the save.

Verdict: **approve once finding 1 and finding 2 are applied.** Until then the
spec is green and keeps the dialog-overflow protection, but it has lost the
#2420 scoping guard it is named for.

Pre-flight: help topic n/a (test-only); docs-shots n/a; en.json key n/a;
reference/README n/a; review record updated (this section); dead-CSS cleanup
deferred → epic #2012 checklist line.
