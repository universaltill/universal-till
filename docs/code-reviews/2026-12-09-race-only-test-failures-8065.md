# Code review: -race-only test failures in internal/data and internal/pages (ut-docs#8065)

- Date: 2026-12-09
- Card: ut-docs#8065 (test-only, universal-till); this PR is **part of** the
  card, which stays open for the items under "Deferred"
- Author: Opus 5.5 (routine `:41`, `lane:cloud-41`)
- Reviewer: Sonnet 5.5, two independent passes (different model from the
  author)

Pre-flight: review record — updated (this file); `web/help/` — n/a (test-only,
no behaviour change); `reference/` — n/a; `README.md` — n/a; `en.json` — n/a;
follow-up — deferred → kept on ut-docs#8065 (card back to Ready).

## What shipped

Three test files, no production code. CI keeps `internal/data` and
`internal/pages` out of its `-race` leg (`ci.yml` ~l.791), so these failures
only show in local `-race` runs.

1. `internal/data/stock_upload_repo_test.go`:
   `TestStockUploadAtTwentyThousandRows_FastAndSaleNeverBlocked` failed under
   `-race` ("a sale waited 1.24s behind the purge's write lock"). Its three
   wall-clock bounds now go through a package-level `raceBound()` (20x under
   `-race`, as #7701 did for the sibling test, whose local closure it
   replaces). The sale-wait bound is capped at 4 s, below the 5 s
   `busy_timeout`, so under `-race` it still asserts "nowhere near the
   timeout". Plain-build bounds are unchanged (2 s, 2 s, 1 s).
2. `internal/data/eod_late_entries_5769_test.go`:
   `TestEODClose_AtomicAgainstConcurrentApply` failed 1 in 4 isolated `-race`
   runs with `SQLITE_BUSY` in the applier goroutine. The closer re-took the
   write lock every 3 ms; under `-race` a close holds it ~40x longer and the
   applier's busy handler backs off in steps of up to 100 ms, so it starved
   to the 5 s timeout. The gap is 150 ms under `-race` only; plain stays 3 ms.
3. `internal/pages/audit_page_test.go`:
   `TestAuditPage_RendersLocaleFormattedCreatedAt` was a real `DATA RACE`
   (found by the full `-race -v` run of this card). It wrote the global
   `time.Local` while plugin idle sweepers (`WasmRuntime.startIdleSweep`,
   #7241), leaked by earlier tests' `plugins.Init` with no `Close`, called
   `time.Now()`. The test now only reads `time.Local`: the expected
   `02.01.2006 15:04` string is derived from the seeded instant's `.Local()`,
   the same conversion the `datetime` template func applies.

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | Nit | The `bound` closure was duplicated in two tests. | **Fixed**: one package-level `raceBound()`; the reviewer confirmed every call site keeps its constants. |
| 2 | Nit | The `raceBound` doc comment was placed between the old test's doc comment and the test. | **Fixed**: helper moved above that comment block. |
| 3 | Medium (deferred) | Twelve more `internal/pages` test files write `time.Local` (`eod_whole_second_5831_test.go:246`, `fiscal_device_page_test.go:553`, `invoice_page_test.go:899`, `journal_page_test.go:663,704`, `my_reports_page_test.go:147`, `order_status_test.go:407`, `reports_page_test.go:1223`, `settings_page_test.go:1454`, `shifts_page_test.go:136`, `sync_api_test.go:123`, `sync_quarantine_page_test.go:94`). Each can race a leaked sweeper the same way. The root fix is to stop leaking sweepers (close the runtime in the shared test helpers, or a `plugins` test hook that disables the sweep, like `SharedCompileCacheForTest`), which touches `internal/plugins` and 56 test files. | **Deferred → ut-docs#8065** (stays open). |
| 4 | Low | In a UTC container the audit test no longer proves `.Local()` is applied. That was already true before (it pinned UTC), so it's not a regression. | Accepted. |
| 5 | Low | The 150 ms gap is empirical; an atomic progress handshake would be deterministic. | Accepted; repeated isolated `-race` runs below. |
| 6 | Info | Starvation explanation, the 4 s cap vs `busy_timeout(5000)` (`internal/db` DSN), builtin `min` on `time.Duration` (go 1.27.1): all checked by the reviewer. | OK |

## Verification

- Plain: `go test -count=1 -run 'TestStockUpload|TestEODClose_AtomicAgainstConcurrentApply' ./internal/data/` passes; `TestAuditPage_` passes with `TZ=UTC`, `America/Los_Angeles` and `Asia/Tokyo`.
- `-race`: the stock-upload test failed before (card report) and passes 3/3; `TestEODClose_AtomicAgainstConcurrentApply` failed 1/4 before and passes 6/6 with the fix (a 10x run is pending; result added in the next commit).
- Full `go test -race -count=1 ./internal/data/` before the EOD fix: only `TestEODClose_AtomicAgainstConcurrentApply` failed (873 s), and the stock-upload test passed.
- `gofmt -l`, `go vet` on both packages: clean. `guard-fixed-dates.sh`: pass.

## Deferred (on ut-docs#8065)

- The sweeper-leak root fix (finding 3).
- The `internal/pages` `-race` segmentation fault from the card. This cycle's
  full `-race -v` run reached ~700 of ~7,600 tests in 20 min (a full run takes
  hours here), so it didn't reach the crash within the card's budget. Its
  progress is recorded on the card.

Verdict: approve (both passes approve-with-nits; nits fixed, finding 3
deferred on the card).
