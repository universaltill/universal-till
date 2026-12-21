# Review — Windows update helper version check + boot note (part of ut-docs#8028)

- **PR:** universal-till#2973, branch `fix/8028-windows-update-version-check` (commit `bc16c61b`)
- **Reviewer:** independent review subagent, different model from the author (Opus 5.5; built by Sonnet), routine `:41` stale-PR sweep, 2026-12-13
- **Verdict:** approve with follow-ups; nothing blocks the merge.

## What shipped
- `windowsUpdaterScript` takes a mandatory `-Version`; after the installer exits 0 it logs
  the ProductVersion of `unitill-pos.exe` / `unitill-desktop.exe`, logs a mismatch when the
  pos exe's X.Y.Z differs from the expected one and keeps the pending marker; unreadable /
  `0.0.0` is logged without claiming a mismatch. Constrained Language Mode-safe operations
  only; wrapped in try/catch so the relaunch always runs.
- `selfupdate.NoteNewerDataAtBoot`: when `db.Open` fails with `ErrDatabaseNewerThanApp`
  (`KindAppOlderThanData`) and a live pending marker names a newer version, raise
  `selfupdate.restart_pending` before recovery mode. Never removes the marker, never changes
  the recovery flow.
- One help sentence each in `web/help/en/recovery.md` and `web/help/en/updates.md`.

## Findings
1. **medium — accepted, deferred to ut-docs#8028.** The boot note only fires while the marker
   is live. If 0.37.1 reached `ReconcileAtStartup` (after a successful `db.Open`) it removed
   the marker, so a later 0.36.3 boot stays silent. The change still helps whenever the marker
   survives. Check the incident's `updater.log` before closing the card; a "last reconciled
   version" record is the candidate follow-up. The PR says "part of", so the card stays open.
2. **low — pre-existing, deferred to ut-docs#8028.** `ReconcileAtStartup`'s restart_pending
   text says "restart the till"; after a logged installer mismatch a restart cannot help.
   Windows should get the installer-log hint and "install vX again" wording.
3. **nit — noted.** The "mismatch keeps the marker" test pins script shape: on exit 0 the
   marker was never removed before either; the runtime change is the added log line.
4. **nit — deferred to ut-docs#8028.** An empty `$want` (unparseable `-Version`) would log
   every exe as a mismatch. Unreachable today (tag pinned to the requested semver, asset in
   signed checksums + Authenticode); optional guard line.

PowerShell read-through (pwsh unavailable): `-File` binds `-Version` as a literal string
(Go per-arg CreateProcess escaping), no injection path; regex anchored and prefix-matching
`X.Y.Z.0`; no `[version]` / `::`; every path reaches the relaunch.

## Verification (reviewer, run)
- `gofmt -l` (touched files), `go build ./...`, `go vet ./internal/selfupdate/ ./internal/app/`,
  `GOOS=windows go vet ./internal/selfupdate/`: pass.
- `go test -race ./internal/selfupdate/ ./internal/app/`: pass.
- `scripts/ci/guard-fixed-dates.sh`: pass.
- TDD re-verified by revert → red → restore → green:
  `TestRun_NotesNewerDataBeforeRecovery` (dropped `noteBootFailure` call),
  `TestWindowsUpdaterScriptMismatchKeepsMarker` (added `Remove-Item $Marker`),
  `TestNoteNewerDataAtBoot` (stubbed to return false).
- Not driven: the real Windows installer / PowerShell helper on a Windows machine.

Pre-flight: help topic updated (recovery.md, updates.md); docs-shots n/a (prose only); reference page n/a (no page documents the updater script or restart_pending boot behaviour); README n/a; en.json/en.meta n/a (no new keys); follow-ups deferred → ut-docs#8028.
