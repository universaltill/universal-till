# Code review: smoke-marketplace decodes the `{data:…}` envelope (ut-docs#7405)

Date: 2026-12-09 · Branch: `fix/7405-smoke-check-updates-envelope` · Lane: `lane:cloud-41`
Author: Sonnet (Dev) · Reviewer/Tester: Opus 5.5 (independent subagent)

## Context

`scripts/smoke-marketplace` step 7 decoded a top-level `updates` field, but
`GET /api/plugins/check-updates` (`internal/pages/plugin_api.go`
`handleCheckUpdates`) answers `{"data":{"updates":[…],"count":n},"error":null}`,
so the smoke always reported 0 updates and skipped the update/rollback steps.

## Change

- `scripts/smoke-marketplace/main.go`: `checkUpdates()` decodes `data.updates`.
  `getVersionHistory()` had the same defect against `handleListPluginVersions`
  (`{"data":{"versions":[…]}}`) and decodes `data.versions` now.
  `baseURL` is a package `var` (test seam) instead of a `const`.
- `scripts/smoke-marketplace/main_test.go` (new): httptest server answering the
  handlers' real shapes; asserts a non-empty answer yields the updates/versions.

## Review findings

- Low, fixed by reviewer: the check-updates fixture used `current_version`;
  `plugins.UpdateInfo` serialises `installed_version`
  (`internal/plugins/update_checker.go:17`). The versions fixture now carries
  `installed_at`/`is_active` (`plugins.VersionInfo`, `rollback.go:47`) and the
  test also asserts `got[1]["version"]`, the value step 10 reads.
- Accepted: `baseURL` const→var. `package main` tool, only the tests write it
  (restored in `t.Cleanup`); no other code assigns it. The tests do not use
  `t.Parallel`, so the shared var is race-free (`-race` clean).
- Out of scope, follow-up card: the smoke cannot run end-to-end today.
  Confirmed the Dev's report: no route serves `GET /api/plugins/catalog`
  (`getCatalog`, main.go:230) or `GET /api/plugins` (`getInstalledPlugin`,
  main.go:266) — the only `/api/plugins` registrations are in
  `internal/pages/plugin_api.go:35-167`, `plugin_page.go:73`,
  `plugin_secret_code.go:72,123`, `plugin_settings_conntest.go:132`, and
  `/api/plugins/catalog` cannot match `{id}/…` patterns, so step 1 fails with
  404/405. The tool also sends no session, so `plugin_management` endpoints
  answer 403. Nothing in CI or the Makefile runs it.

## Verification

- Red: in a scratch copy with only the two decodes reverted (fix's `baseURL`
  var kept so the test compiles), both tests fail: `want 1 update for
  task-runner, got []` and `want 2 versions, got []`. Green on the branch.
- `gofmt -l scripts/smoke-marketplace` empty; `go vet`, `go build` clean;
  `go test -race -count=1 ./scripts/smoke-marketplace/` ok;
  `golangci-lint run ./scripts/smoke-marketplace/...` 0 issues.
- Guards pass: fixed-dates, data-access, core-neutral, mail-addresses,
  netaccess, card-data-schema, kiosk-engine, e2e-no-update-check,
  private-repo-links.

Verdict: approve.

Pre-flight: help topic → n/a (dev tool, no shop-owner surface); `en.json` keys → n/a; reference/contract → n/a; README → n/a; mirrors → n/a; follow-ups → smoke catalog/installed endpoints + auth (new card).
