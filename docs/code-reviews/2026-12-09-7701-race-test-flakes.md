# Code review: race-only test flakes (ut-docs#7701)

- Date: 2026-12-09
- Card: ut-docs#7701 (test-only, universal-till)
- Author: Dev agent (Sonnet)
- Reviewer: Opus 5.5 (independent, different from the Sonnet author)

## What shipped

Two test files, no production code (AC4):

1. `internal/pages/main_receipts_source_test.go`: the `fakeMainReceipts.delay`
   field becomes `atomic.Int64` (nanoseconds). The httptest handler goroutine
   reads it with `.Load()`; `TestMainReceiptsSource_TimesOutAndDoesNotCacheFailures`
   writes it with `.Store()` before the first request and again (to 0) after
   the timed-out request, while the server goroutine may still be running.
   That second write was the data race (AC1).
2. `internal/data/stock_upload_repo_test.go`:
   `TestStockUploadPendingAndHasSendable_FastWithRandomCloudIDsAndUnlinkedMarks`
   gets a local `bound(d)` that multiplies its three wall-clock limits
   (100 ms, 100 ms, 3 s) by 20 when the existing `raceEnabled` build-tag
   constant is true. The limits without `-race` stay the same (AC2).

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | Low | The three `t.Fatalf` messages did not show the bound in force. Under `-race`, a failure would read "took 2.4s" with no hint that the limit was 2 s rather than 100 ms. The architect notes asked for the bound in the message, and the precedent (`item_sku_plan_test.go`) includes it. | **Fixed by reviewer**: each message now ends `want under %v` with `bound(...)`. A `t.Logf` of the measured duration was also added in the passing branch, matching the precedent's `t.Logf`, so later changes to the multiplier can be checked against real numbers. Diff below. |
| 2 | Info | Other fields shared with the handler goroutine: `status` and `body` are set only in the constructor literal, before `httptest.NewServer` starts, so the server start orders them before any read. `calls`, `auth` and `path` were already atomic. No other test in `internal/pages` uses `fakeMainReceipts` or `.delay` (checked with grep). `src.now` is reassigned in the test, but `fetch` is synchronous, so no goroutine reads it concurrently. | Accepted: no further race. |
| 3 | Info | Is the 20x multiplier reasonable? Measured on this box: without `-race`, 16 ms / 8.6 ms / 248 ms against limits of 100 ms / 100 ms / 3 s. With `-race`, ~450 ms / ~260-325 ms / ~9.3-9.7 s against limits of 2 s / 2 s / 60 s. That is about 30-40x slower, which matches the "~40x" in `race_on_test.go`, and leaves 4-7x headroom under `-race`. The precedent uses 10x on a 1 s budget. 20x on these tighter budgets gives similar headroom. | Accepted. |
| 4 | Info | The comment "CI runs without -race" is true for `internal/data`: `ci.yml` (around line 791) keeps `internal/pages`, `internal/plugins` and `internal/data` out of the `-race` leg. `internal/pages` runs under `-race` in CI only for `-run 'FiscalDevice|FiscalProvider|SigningDevice'`, which does not match `TestMainReceiptsSource*`. Both flakes therefore show up only in local or ad-hoc `-race` runs. The fix is still correct, because a real data race in a test is a bug. | Accepted. |
| 5 | Info | Fixed-date guard: no dates were added. `guard-fixed-dates.sh` passes. | OK |

Reviewer edit (worktree, `internal/data/stock_upload_repo_test.go` only):

```diff
 	if d := time.Since(start); d > bound(100*time.Millisecond) {
-		t.Fatalf("Pending(500) took %v at 20,000 linked items", d)
+		t.Fatalf("Pending(500) took %v at 20,000 linked items, want under %v", d, bound(100*time.Millisecond))
+	} else {
+		t.Logf("Pending(500): %v", d)
 	}
 ...
-		t.Fatalf("HasSendable took %v with 2,000 unlinked marks ahead", d)
+		t.Fatalf("HasSendable took %v with 2,000 unlinked marks ahead, want under %v", d, bound(100*time.Millisecond))
+	} else {
+		t.Logf("HasSendable: %v", d)
 ...
-		t.Fatalf("paging all 40 pages took %v", d)
+		t.Fatalf("paging all 40 pages took %v, want under %v", d, bound(3*time.Second))
+	} else {
+		t.Logf("paging all 40 pages: %v", d)
```

## Extra verification (reviewer, in the detached review worktree)

- **TDD re-verified (red).** I restored the old fake with
  `git checkout HEAD~1 -- internal/pages/main_receipts_source_test.go`, then ran
  `go test -race -count=2 -run TestMainReceiptsSource ./internal/pages/`. Result:
  `WARNING: DATA RACE`, `testing.go:1865: race detected during execution of test`,
  `--- FAIL: TestMainReceiptsSource_TimesOutAndDoesNotCacheFailures`, `FAIL`.
- **Restored (green).** `git checkout HEAD -- internal/pages/main_receipts_source_test.go`.
- `go test -race -count=3 -timeout 30m -run 'TestMainReceiptsSource|TestStockUploadPendingAndHasSendable' ./internal/pages/ ./internal/data/`:
  `ok internal/pages`, `ok internal/data`. I ran it twice: before the reviewer
  edit (52.8 s / 176.7 s) and after it (43.6 s / 150.8 s).
- Same tests without `-race`: `ok` for both packages.
- `gofmt -l internal/pages internal/data`: no output. `go vet ./internal/pages/ ./internal/data/`: clean.
- `bash scripts/ci/guard-fixed-dates.sh`: `no fixed date in 2026-12-09..2027-02-07`.

Pre-flight: help/docs-shots n/a (test-only); en.json n/a; README n/a; no
production behaviour change so no reference doc; review record updated.

## Verdict

**Approve.** Both fixes are correct and kept to the card's scope. The race
is confirmed to come back when the fix is reverted. The reviewer's
message/log tweak is included.

## Tester (separate Sonnet agent, main checkout)

- `gofmt -l .`, `go build ./...`, `go vet` (pages, data): pass. `golangci-lint run ./internal/pages/... ./internal/data/...`: 0 issues.
- `go test -count=1 ./internal/pages/ ./internal/data/` (full packages, no race): ok (607 s / 76 s).
- `go test -race -count=1 ./internal/pages/ ./internal/data/` (full packages): two failures, neither in the diff.
  `internal/data` `TestStockUploadAtTwentyThousandRows_FastAndSaleNeverBlocked` (a sibling test with
  wall-clock bounds that don't account for `-race`), and `internal/pages` killed by `signal: segmentation fault`
  with no Go trace or race report. Neither run reported `DATA RACE`. Filed as ut-docs#8065.
- No driven app run: test-only change, nothing user-facing.

## Deferred

- ut-docs#8065: the race-aware bound for the 20k-row sale-wait test, and the `internal/pages` segfault under `-race`.
