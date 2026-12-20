# Till auto-update: stage early, install in the window (ut-docs#8493, slice 1)

Status: reviewed with `/code-review medium` (2026-12-20): 8 findings, all
fixed with tests. A second review found 5 more (a successful staged install
started a second update; a late install could restart the till in trading
hours; swap during shutdown; repeat download before restart; disk check).
All fixed with tests; these last fixes are not re-reviewed. Draft PR.

Scope: release-archive installs (Linux, Pi, portable macOS), main and standalone tills.

Look hard at:
- `selfupdate/verified.go`: signature check split into `checkSignature`, reused offline.
- `selfupdate/stage.go`: `stopStaging` lock order; re-verification before install.
- `pages/update_api.go`: when the window installs the stage, discards it, or applies latest.

Local checks (Windows only): new tests pass; with `hostGOOS=linux` the
`selfupdate` package fails the same 6 tests before and after; update tests in
`pages` fail the same 2 before and after. The full `pages` package hit the
10 minute timeout. Not run: golangci-lint, guard-i18n.

Known gaps: no chip or Install now; manual "Update now" still downloads again;
a stage made stale by a manual update stays on disk until the next release.
