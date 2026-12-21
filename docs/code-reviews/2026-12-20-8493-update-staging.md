# Till auto-update: stage early, install in the window (ut-docs#8493, slice 1)

Status: merged (universal-till#3080). Reviewed with `/code-review medium`
(2026-12-20) twice: 8 findings, then 5 more (a successful staged install
started a second update; a late install could restart the till in trading
hours; swap during shutdown; repeat download before restart; disk check). All
fixed with tests. The last round of fixes was not reviewed again; it was
tested on Linux instead (below).

Scope: release-archive installs (Linux, Pi, portable macOS), main and standalone tills.

Look hard at:
- `selfupdate/verified.go`: signature check split into `checkSignature`, reused offline.
- `selfupdate/stage.go`: `stopStaging` lock order; re-verification before install.
- `pages/update_api.go`: when the window installs the stage, discards it, or applies latest.

Local checks on Windows: new tests pass; with `hostGOOS=linux` the
`selfupdate` package fails the same 6 tests before and after; update tests in
`pages` fail the same 2 before and after. The full `pages` package hit the
10 minute timeout. Not run: golangci-lint, guard-i18n.

Linux checks (Ubuntu in WSL2, amd64, 2026-12-21, head `ebfdea62`): the
`selfupdate`, `updates` and `TestStage_` tests all pass, including the 6 that
fail on Windows. A 0.43.0 build of the branch against the real v0.44.0
release:
- downloaded outside the window: checksum OK, not installed;
- in the window with a basket open: not installed;
- basket emptied: installed and restarted about 16 s later, 0.44.0 up, stage
  folder removed, `.bak` and `web.bak` kept;
- no network (`unshare -rn`): installed from the stage and restarted.
GitHub's unauthenticated rate limit answered 403 during the test; the
download backed off and the till kept running.

Not tested on a real system: Raspberry Pi (arm64), running under systemd, the
signature check (the test build has no release key), shutdown during a
download, a newer release appearing at window time.

Known gaps: no chip or Install now; manual "Update now" still downloads again;
a stage made stale by a manual update stays on disk until the next release.
