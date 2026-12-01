# Review: notification centre, batch 1 (ut-docs#6382: #6384, #6385, #6386, #6387)

- **Change**: branch `feat/6382-notification-center` on top of `d1313f82e`
  (main has moved since; nothing here touches the files main changed after
  that, see Deferred). ADR-0193 (accepted 2026-12-01), design
  `reference/notification-center-design.md`.
  - #6384: migration `139_notifications.sql` rebuilds `cloud_notices` as
    `notifications` (rows copied, `source='cloud_notice'`) and renames the
    permission `notices.view` to `notifications.view` (grants and revokes
    copied). `internal/notify` (pure: kind registry, bounds, safe-target
    registry, `Service`), `internal/data/notifications_{repo,local}.go`
    (one eviction function for Mirror and Raise), `internal/memavail`, the
    dark switch `POST /api/settings/notifications` (per-till, default off).
  - #6385: `/notifications` page, bell (change token, 204 when unchanged),
    strip, toast, row/detail/read/dismiss/undo/ack/read-all routes, Menu tile,
    mounts switched by `{{ if notificationcenter }}` (flag off = old markup).
  - #6386: guards `guard-notification-footer-chips.sh`,
    `guard-notify-producers.sh` (+ `_test.sh`, wired in `ci.yml`), the
    registry and kind-literal Go tests, `notify_targets_test.go`.
  - #6387: `update.available` and `update.release_notes` producers,
    `httpx.CurrentUpdateState` as the one state source for chip and row,
    `updates.SetStatusHook`.
- **Pipeline**: BA, Architect, UX on Opus; Dev passes A and B/C on Sonnet;
  Tester on Opus (FAIL with 3 blockers, then the Dev fix pass and a Tester
  docs-shots run). **Review**: one combined Reviewer, Opus 5.5 (Fable was
  unavailable today; Opus is the different model from the Sonnet Dev).
- **Pre-flight**: till user-visible behaviour: updated (new topic
  `web/help/en/notifications.md` claiming the routes, `notices.md` permission
  name fixed in this review, `docs/sale-screen-notifications.md`,
  `make docs-shots` re-run after the review's changes). New `en.json` keys:
  English + `en.meta.json` + `areas.json` only (ADR-0160). ADR: ADR-0193
  already accepted, nothing contradicts it. README: n/a (no claim changed).
  Plan/price, my./admin. UI, plugin host function: n/a. Migration: new file,
  checksum pinned. Follow-ups: see Deferred.

## Findings

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| R1 | should-fix (guard integrity) | `internal/notify/registry.go` `RegisterForTest`, `internal/updates/updates.go` `StubStatus` | Dev fix pass 1 turned both test-only exported seams into `var X = impl` **so that the deadcode guard stops seeing them** (the comment said so). That hides the finding the guard exists to show; the guard's own header says a test-only exported helper is a real baseline entry that lands in a separate baseline-only PR (ut-docs#3406). It also left a reassignable exported var in production. | **fixed**: `StubStatus` deleted. Its only job was to fake the last check's `Latest`, so a production seam replaces it: `httpx.UpdateLatest` (default `updates.Current().Latest`), read by `CurrentUpdateState` and by `reconcileUpdateNotification`; the producer tests stub that (`stubLatest`/`setLatest`). `RegisterForTest` is a plain `func` again (pages tests genuinely need pinnable/dot/critical test kinds from another package, so `export_test.go` cannot serve them). The deadcode guard now reports exactly one new entry, `internal/notify/registry.go: unreachable func: RegisterForTest`; the one-line baseline-only change is prepared as `temp/epic-notifications/deadcode-baseline-6382.patch` and must merge **before** this PR (precedent `OverrideChannelForTest`, b222f1e6d). |
| R2 | should-fix (authz) | `notifications_page.go` `POST /notifications/{id}/undo` | Undo was the one write not scoped to the viewer: an operator with `notifications.view` but not `settings` could undismiss a settings-only row (e.g. the update row) within the 30 s server window and receive its row fragment. Tester noted it as minor. | **fixed** (TDD): `TestNotifications_UndoIsViewerScoped` (custom role with only `notifications.view`) was red ("the row must stay dismissed after a refused undo, archive = []"), the handler now `get`s the row through the viewer-scoped query first; green. |
| R3 | should-fix (test gap) | `notify.NewService` default clock | Dev fix pass 3 moved the default clock from `time.Now` to `clock.Now` (correct: the cloud pull stamps rows with `clock.Now`, which docs-shots pins), but added no test. | **fixed**: `TestNewService_DefaultClockIsTheTillClock`. Re-verified: mutating the default back to `time.Now` makes it fail, restored it passes. Judgement on (b): the change is right; the page's open-row read stamp on `noticesNow()` is display only. |
| R4 | nit (stale doc) | `web/help/en/notices.md` | Migration 139 renames the permission on every till, flag on or off, so the Notices topic told admins to grant "the Notices permission", which no longer exists on the Permissions page. | **fixed**: "the Notifications permission". docs-shots re-run (topic markdown hash). Other locales drift until Weblate (`guard-help-drift` warns only). |
| R5 | nit | `scripts/ci/notify-producers.txt` | Comment still said "the 138 test". | **fixed** ("139"). |
| R6 | low (mixed version, display) | `/users/permissions` on a replica | A 139 replica pulling from a pre-139 main gets `notices.view` back into `permission_actions` and keeps it forever (that table is never pruned, and its `role_permissions` rows are skew-protected). The matrix then shows it under "Other" with the deleted label key. Grants are safe (`TestAdminSync_Pre139PrimaryDoesNotRevokeNotificationsView`). Replicas follow their main's version (ut-docs#2738), so the window is small. | **deferred**: epic #6382 checklist line for the flip card (hide or clean the legacy action; `permissionHiddenActions` cannot list an action the fresh DB no longer has, so it needs a small test change). |

Checked with no finding:

- **Role gating**: every centre route runs `notifGate` (404 flag off, 403
  without `notifications.view`) except bell/strip/toast, which answer an
  empty 200 (bell: no count query without the permission; strip: ADR-0176 §9
  read-only exemption, critical platform rows only). Rows are filtered by
  `required_permission` in SQL (`scope`); every write `get`s through that
  scope first (now including undo). Target buttons also re-check the
  target's own permission. The dark switch needs `settings`, is demo-denied
  and audited.
- **CSRF**: the new POSTs follow the app's model (session cookie
  `SameSite=Lax`, htmx POSTs); no state-changing GET beyond the
  `?open=` read mark the legacy inbox already had.
- **XSS / deep links / open redirect**: local titles and bodies are locale
  strings with `html.EscapeString`-ed params; cloud titles escaped, bodies
  through the existing `noticeBody`. Local hrefs only from `notify.Href`
  (registered relative path, no `//`, `\`, `..`, `://`, pattern-checked
  params); cloud links only through `cloudnotice.ParseLink` (route allow-list
  or https on a universaltill.com host, revalidated on read). `?go=1`
  redirects only to the stored, re-validated internal target; external
  links are plain `target=_blank` anchors, never an HX-Redirect.
- **Migration 139**: append-only new file, checksum pinned, one
  transaction (copy, drop, indexes, permission copy then delete, children
  first). All 18 old columns copied; new columns defaulted. No FK onto
  `cloud_notices`; no other code names it (`guard-notify-producers` (c)).
  Mixed version both ways: an old replica keeps `notices.view` (skew
  protection), a new replica keeps `notifications.view` (test above).
  ut-cloud and plugins never name `notices.view`.
- **Offline-first**: no network on any notification path; producers run at
  boot, on the toggle, on the update checker's goroutine and on the stuck
  decision, never on a request render or the sale path
  (`TestNotificationRenders_NeverRaise`). Toast poll still skipped while the
  payment overlay is open.
- **Bounds**: 100 rows / 256 KiB across sources, 10 per local source,
  ranks read/dismissed, expired, unread, critical-or-pinned; new row evicted
  first means `ErrFull`/`ErrProducerCap` and the transaction rolls back;
  memory floor; hourly `PurgeLocal`.
- **Flag off**: the mounts, chip and menu tile render the old bytes
  (`notificationcenter` false); `noticesEnabled` unchanged; sell-screen cache
  key carries the flag. Only always-on changes: the permission rename (label
  "Notifications"), the table rename, `/notifications` reserved for plugin
  pages, the hourly purge (no local rows exist while off).
- **SQL only in `internal/data`**; i18n English only; no leftovers beyond
  the legacy slice ADR-0193 decision 15 keeps until the flip card.
- **Dev's Bash-made edits** (dev-BC.md deviation 8): every listed file read
  in the diff; nothing stray.

## Verification (this review, worktree)

- `go build ./...`, `gofmt -l`, `golangci-lint run` on notify/updates/httpx/pages: clean, 0 issues.
- `go test -p 4`: `internal/notify/...`, `updates`, `httpx` ok; `internal/db`
  (`Migration139|ShippedMigrations|Migration033`) ok; `internal/data`
  (`Notif|Notice|AdminSync_Pre139|Mirror`) ok; full `internal/pages`, `ui`,
  `server` ok (pages 459 s); `cloudsync`: only `TestChannelOrderVendoredSchemaIsCurrent` fails, the known local ut-docs contract drift that also fails on a clean tree (Tester note; not this change).
- Guards: `guard-notify-producers.sh` + `_test.sh`, `guard-data-access.sh`,
  `guard-help-topics.sh` pass; `guard-deadcode-baseline.sh` reports only
  `RegisterForTest` (expected until the baseline PR merges);
  docs-shots: `make docs-shots` in `ut-docshots-arm` after the review's edits, 232 passed; only `manifest.json` (notices topic hash, notifications entry, surface hashes) and the four new `notifications.png` differ from main, no existing PNG changed; `guard-docs-shots.sh`, `run-docs-shots-guard.sh`, `guard-docs-shots_test.sh` pass.

## Verdict

**APPROVE**, on two conditions: the `RegisterForTest` baseline-only PR merges first (otherwise the `deadcode` job is red, by design), and the PR runs the normal CI gate. No design issue; R1 to R5 fixed in the worktree (uncommitted, as briefed).

## Deferred

- R6 (epic #6382 checklist, flip card).
- Baseline-only PR for `RegisterForTest` (patch ready), to merge first.
- Branch is behind `origin/main` (1c474e398); per the owner rule it is not
  rebased for that alone. Before the PR: `guard-core-neutral.sh` and
  `guard-deadcode-baseline-growth.sh` read `origin/main`, so re-run them on
  the PR's merge ref (CI does).
- From the Tester/Dev notes, unchanged: e2e spec for the centre (#6392),
  `sb-update` switching to `updatestate` and the legacy deletions (flip
  card), real Pi/WebKitGTK and touch checks.

## Addendum: CI fix after push (locale-render-audit)

- Finding (CI, de render audit): `/tills` showed "Notices" (`settings.notices.title`, unchanged, de pack lags). On main the audit defers it as pack lag; this branch had deleted `permissions.action.notices.view` (also "Notices"), and the audit's `lagKeyOnlyValues` treats a removed base key as still owning its text, so the deferral stopped.
- Rejected fix: relaxing the audit rule in `e2e/tests-i18n-audit/lib/new-keys.js` (an existing test deliberately pins it).
- Fix: keep `permissions.action.notices.view` ("Notices", en + en.meta.json). This also covers this review's deferred item in part: a leftover `notices.view` grant on a replica that pulled from a pre-139 main now shows a name, not a raw key (hiding it stays on epic #6382 for the flip card).
- Verified: `partitionFindings` on the real catalogs (head en, origin/main en, ut-translations de) → 0 failures, 1 deferred-lag; guard-i18n, guard-i18n-meta, internal/pages Permission|Notification|Notices|I18n|Locale tests green.
