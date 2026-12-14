# Review: recovery page shows no raw error, calm heading (ut-docs#8151)

Date: 2026-12-14. ADR-0257 decision 5 leftovers; most of the card shipped in d4a59f7f. `POST /api/recovery/retry` stays for T3 (ut-docs#8152, boot supervisor) and is out of scope here.

Pre-flight: `web/help/en/recovery.md` updated (detail goes to the log, see "Where the till's log is"); `en.json` key `recovery.auto.title` added with `en.meta.json` metadata, `recovery.title` and `recovery.for_support` removed from `en.json`, meta and the shrink-only baseline; other locales untouched (Weblate, ADR-0160); `README.md` updated (stale "retry button" → "retry endpoint", review fix); docs-shots n/a (no shot covers the recovery page); `reference/` n/a (no page describes the support line); translated help topics (de/ar/fa/tr) n/a: English-only change, they already lag the d4a59f7f wording (no Retry button) and drift is warn-only.

## What changed

- `internal/recovery/page.go`: `Detail` is no longer passed to the template. The raw error stays in the log via `serve.go` `bootFailedLine`.
- `templates/recovery.html`: the collapsed "For support" `<details>` is gone; `<title>` and `<h1>` use `recovery.auto.title` ("Your till is paused"); dead `.detail`, `.support` and `button` CSS removed. Chip, message, ref code and the safe-mode blocks are unchanged.
- Tests: new `TestServe_PageNeverShowsRawErrorOrRecoveryModeTitle`; `TestServe_PageShowsDetailAndRefCode` inverted and renamed `TestServe_PageShowsRefCodeNotDetail`.

## Review

Opus 5.5 (independent; Sonnet built it). Verdict: approve.

- Correctness: `Failure.Detail` still feeds `bootFailedLine` (serve.go:121), so nothing is lost for support. No other template, e2e spec, mobile or cmd code reads `recovery.title`, `recovery.for_support`, "Recovery mode" on the page or the removed detail block (grep over `e2e web/ui internal mobile cmd`). The `cmd/unitill-desktop` startup-failure window has its own detail line; it is a different surface and not in this card.
- i18n: new key English-only with description, `review: standard`, `max_length: 30`; removed keys gone from the baseline (shrink-only). Template uses `{{ T }}` only. CSS uses logical properties only.
- R1 (Low, fixed): `README.md` still spoke of the recovery screen's "retry button", which no longer exists on the page; now "retry endpoint" (the endpoint still exists until #8152).
- R2 (Nit, for the orchestrator): untracked `temp/8151/dev.md` (author's note) is not git-ignored; do not stage `temp/`.

## Verification

- TDD re-verified by the reviewer: with `page.go`, `recovery.html` and `en.json` stashed, `go test ./internal/recovery/ -count=1 -run 'RawError|RefCode'` fails (`page leaks the raw error text`, `page still says "Recovery mode"`, `heading "recovery.auto.title" missing`; `recovery page must not show the raw detail`); restored, both pass.
- `go test ./internal/recovery/ ./mobile/ -count=1`: ok, ok.
- `gofmt -l internal/`: empty. `go vet ./internal/recovery/`: ok. `golangci-lint run ./internal/recovery/...`: 0 issues.
- `guard-i18n.sh`, `guard-i18n-meta.sh`, `guard-help-topics.sh`, `guard-rtl-logical-css.sh`: all pass.
- Rendered page (KindMigration, via the test harness `appOlderPage`): heading "Your till is paused", chip "Update paused", calm message, ref code `AAAA-BBBB`, no detail text. No driven run (budget; page is static server-rendered HTML fully covered by the harness).

## Deferred

- `POST /api/recovery/retry` removal: ut-docs#8152 (T3).
- Translated recovery help topics lag the English (Retry button wording): help translation, not this card.
