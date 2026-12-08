# Code review — lazy EnsureRegistered applies the ADR-0200 guards (ut-docs#7657)

Branch `fix/7657-ensure-registered-guards` (commits 562fb6e27, 558f2f92d plus
the review fixes below). Reviewer: independent Opus reviewer; code by a Sonnet
Dev, tested by the Tester role, UX-gated.

## What shipped

- `internal/enroll/enroll.go`: the lazy fallback `EnsureRegistered` (plugin
  install / store download / TSE kickoff / cloud install directive) now
  passes `ReportingAllowed` before its automatic register, not only the stop
  switch: release build (or the e2e seam), not demo / never-register, setup
  completed, current notice shown, served country, not a replica. Each
  distinct skip reason is logged once (`logLazySkip`), not once per click.
- `internal/pages/plugin_api.go` + `plugins_store_page.go`: install and store
  download return **409** with `plugins.install.error.usage_facts_off`
  (stop switch on) or `plugins.install.error.notice_pending` (notice not
  shown) when that guard left the till without a store identity. Other
  guards (dev, demo, never-register, country, replica, setup) are not
  operator-fixable here and keep the existing error path.
- Two new `en.json` keys with `en.meta.json` metadata (English only,
  ADR-0160); the store detail page's JS error map names both.
- Tests: `internal/enroll/ensure_registered_guards_7657_test.go` (one row per
  guard + all-pass + e2e-seam rows), `internal/pages/lazy_register_refusal_7657_test.go`;
  existing lazy-register tests got the setup/notice/release state they now
  need (setup only, no assertion loosened — Tester checked every hunk).

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| T1 | must-fix | Tester: the `replica` row passed with the guard removed — with no `sync.bearer` `registerOnReplica` failed before any network call, and the fake only counted `/stores/register`. | **Fixed**: row sets `sync.bearer`, points `sync.primary_url` at a counting httptest server, asserts cloud + main hits = 0. Verified in a throwaway copy: guard reverted to stop-switch-only → `main till hit 1 times, want 0` (FAIL); real tree → PASS. |
| T2 | should-fix | Tester: no handler test for `notice_pending`. | **Fixed**: `TestInstallFromMarketplace_NoticePendingSaysSo_7657` (release, setup done, stop off, notice unset → 409 `notice_pending`, zero cloud hits). Verified in the copy with `lazyRegisterRefusalKey` short-circuited → FAIL; real tree → PASS. |
| T3 | must-fix (CI) | Tester: `guard-docs-shots.sh` failed on `plugins_store_detail.html` (two JS map entries, no rendered pixel); blocks on push to main. | **Fixed**: `scripts/ci/update-docs-shots-surface-hash.sh` refreshed `web/help/img/manifest.json`; guard passes. The commit carrying it needs the `Docs-Shots-Unchanged: true` trailer. |
| U1 | — | UX gate: full Settings paths in both messages; the store page maps both keys (558f2f92d). | Shipped. |
| R1 | nit | `logLazySkip` is load-then-store on an `atomic.Value`, so two concurrent clicks can both log the same reason once. Worst case is one duplicate line; no data race (`-race` clean). | Accepted. |
| R2 | nit | `lazyRegisterRefusalKey` re-reads `ReportingAllowed` after `EnsureRegistered`; a stop toggled between the two reads yields the other path's error. Harmless (stays fail-closed, no request leaves). | Accepted. |
| R3 | info | Security/privacy walk: every automatic `EnsureRegistered` caller (install, download, TSE kickoff `setup_tse.go:333`, cloud directive / setup base plugins `cloudsync_wire.go:2047`) now passes the full guard set before any network call; setup marks `setup.completed` and the notice before `installBasePluginsForSetup`, so first-boot base plugins still register (setup tests green). Explicit operator paths (claim, Pair, new shop, move, RegisterNow) don't go through `EnsureRegistered` — not blocked. The 409 return sits after the `device_live` check and before `checkinAfterRegistration` / `EnsureSigningKey`, so no signing-key fetch or check-in leaves either. | No change. |
| R4 | info | `html/template` escaping: the two map entries sit in a JS string context; `notice_pending`'s `"` and the `→` are JS-escaped by the template engine (same pattern as the neighbouring keys). | No change. |

## Verification

- `go build ./...`, `go vet ./internal/enroll/ ./internal/pages/`: clean.
  `gofmt -l internal/`: no output. `golangci-lint run ./internal/enroll/... ./internal/pages/...`: 0 issues.
- `go test ./internal/enroll/ -race -count=1`: ok on re-run. The first run hit a
  data race in `TestPairRejoinNeverLogsTheCodeOrToken` (`rejoin_owner_test.go:191`
  reads its log-capture `strings.Builder` while a goroutine from `pair()` still
  logs through `logging.teeCapture`). That test and `pair.go` are untouched by
  this diff: a pre-existing flake, listed under Deferred.
- `go test ./internal/pages/ -count=1 -timeout 20m -run 'Lazy|Plugin|Install|Store|Download|Setup|Enrol|NoticePending|UsageFacts'`: ok.
- Tester (earlier, on 558f2f92d): `go test ./internal/plugins/` ok; guards i18n,
  i18n-meta, rtl-logical-css, data-access, core-neutral, fixed-dates,
  compliance-claims, competitor-naming, no-native-confirm, no-showmodal,
  store-strings, page-http-error, no-inline-handlers, mail-addresses,
  private-repo-links all pass. Re-run here: guard-i18n, guard-i18n-meta,
  guard-docs-shots pass.
- False-pass checks (Tester + this review, throwaway copies only): reverting
  the guard fails 7 enroll rows plus the strengthened replica row; disabling
  the refusal fails all three handler tests.
- **Driven run (Tester, real binary** built with `buildinfo.Version=0.37.0`,
  fresh data dir, marketplace URL at a logging fake): stop switch on → install
  and store download both return 409 `plugins.install.error.usage_facts_off`;
  the fake marketplace logged **zero requests**; the till logged one
  `plugin-download registration skipped (stopped)` line for two clicks.

## Verdict

**Approve** with the review fixes above (in the working tree, not yet
committed).

## Deferred

- Flaky race in `TestPairRejoinNeverLogsTheCodeOrToken` (log capture read
  while `pair()`'s goroutine still logs). Pre-existing, unrelated; Backlog card.

- Pre-existing, out of scope (Tester observation): on an unregistered till the
  download path still calls `POST /api/v1/downloads/tokens` and
  `GET /ui/api/signing-key` with no identity when a non-operator-fixable
  guard refused registration. Worth a Backlog card (fail before the network
  when there is no store identity).
- The browser rendering of the two new messages on the store page was not
  looked at in a browser (keys and mapping verified by tests/guards only).

Pre-flight: help topic n/a (error messages only, no new screen or flow; docs-shots surface record refreshed) · `reference/` n/a (ADR-0200 already states the guards apply to all automatic registration) · README n/a (unchanged claims) · new `en.json` keys → `en.meta.json` updated · translations n/a (Weblate, ADR-0160) · mirrors n/a (no manifest/host-function change) · review record: this file · follow-up: the download-token request above → Backlog card to be filed by the Scrum Master.
