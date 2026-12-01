# Review: Test connection buttons on plugin settings (ut-docs#5961), fix round

Date: 2026-11-30. Branch `feat/5961-settings-test-connection`. Lane `lane:cloud-41` (routine `:41`).
Earlier rounds (BA, Architect, UX, Dev, Tester, review 1) are in the ut-docs#5961 comments of 2026-11-22.

## What shipped this round
- Merged `origin/main` (652 commits). Conflicts: `demo_mode.go` (both denied-route groups),
  `plugin_settings_page.go` (GET render passes `SecretCode` and `Tests`; both register calls),
  `en.meta.json`, `app.css` (both sides), help image manifest (main's).
- Review 1 should-fix items:
  1. The auto-run element has its own `hx-sync="closest .ps-test:drop"`, so it no longer inherits the
     form's `this:drop` and a Save pressed during a running test is not dropped.
  2. `app.js`: the global `responseError`, `sendError` and `timeout` handlers skip elements inside
     `[data-own-error]` (the run element and Try again), so only the inline notice shows.
  3. One persistent `#ps-test-live` region (`role=status`, `aria-live=polite`, on `<body>`, reused across
     boosted visits) is filled by `announce()`. The `.ps-test` line itself no longer has `role=status`.

## Review 2 (Opus 5.5, independent; Sonnet built)
Verdict: ship after fixes. All three should-fix findings were fixed in this branch:
- should-fix: the Go assertion for item 1 was a false pass (the fallback `<template>`'s Try again carries the same
  attributes). It now cuts the body before the template. Re-verified: the test fails with the attribute removed
  and passes with it restored.
- should-fix: `data-own-error` was checked only on `responseError`; the `sendError` and `timeout` banners
  still showed. Fixed.
- should-fix: every boosted visit appended a second `#ps-test-live`. It is now reused and cleared. Fixed.
- nit (fixed): a stale template comment.
- nit (accepted): one shared live region, so with several tests a later result can replace an earlier one
  before it is spoken. A Save normally runs one test.
- nit (accepted): the 422 "not run" note is not announced. Focus moves to the invalid field, which is announced.
- pre-existing, not this change: the full-page (no-JS) 422 render has no `SecretCode`.
Merge resolutions were checked: main's shop-type routes are intact, and both form re-renders pass `Tests`.

## Verification
- Tester (Sonnet, separate agent), on the round-1 fixes: `go test ./internal/pages/... ./internal/plugins/...` pass
  (plugins needs `-timeout 45m` on a 4-CPU box), `go vet ./...` pass. The e2e specs 5961 and 4160 pass (17/17),
  including "Save still saves while a slow test is running" and fa at 360/390. Driven screenshots at 1024x600
  (en) and 390 (fa) after an HTTP 500 on run: no global banner, the inline notice and Try again show, and
  `#ps-test-live` matches. 71 of the 73 build-job guards pass; the other two need tools absent here
  (shellcheck, catimport tags).
- After the review-2 fixes: gofmt, build, `go test ./internal/pages/ -run 'SettingsTest|PluginSettings'`
  and guard-i18n pass. e2e was not re-run after the review-2 fixes.

## Open before merge (closed 2026-12-01, PR sweep, routine `:41`)
- Merged main (21 commits, clean, no conflicts) and ran `make docs-shots` on the Linux cloud image: 228 shots
  passed, `guard-docs-shots.sh` passes. Every PNG differs by font anti-aliasing only (the reused Chromium is
  158, the pin 149 - the same warning as the 11-28 regenerations); `manifest.json` changes only the `en/plugins`
  topic hash and the four surface files this PR touches.
- Re-ran e2e specs 5961 and 4160 after the review-2 fixes: 17/17 pass (incl. "Save still saves while a slow
  test is running" and fa at 360/390).
- On the merged tree: `go vet` of pages/plugins, `go test ./internal/pages/ -run 'SettingsTest|PluginSettings|ConnTest|7596|7452|7314'`
  and guards i18n, i18n-meta, help-topics, docs-shots, no-showmodal, no-native-confirm, rtl-logical-css pass.
  The full suite runs in CI.

Pre-flight: till user-visible behaviour: help topic `plugins` updated in round 1; docs-shots regenerated 2026-12-01
(see above). reference/plugin-views.md + plugin-manifest.md + plugin-architecture.md updated on ut-docs
`docs/5961-settings-test-ask`. en.json keys have en.meta.json entries (English only, ADR-0160).
No new ADR (ADR-0121 S5 covers it). No mirror or contract touched. Follow-ups: none new.
