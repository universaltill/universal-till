# Code review: internal/pages tests stop leaking plugin idle sweepers (ut-docs#8065)

- Date: 2026-12-09
- Card: ut-docs#8065, "Still open" item 1 (root fix) of the earlier part
  (`2026-12-09-race-only-test-failures-8065.md`, universal-till#2970)
- Author: Sonnet 5.5 (Dev subagent), orchestrated by routine `:41`
  (`lane:cloud-41`)
- Reviewer: Opus 5.5, one independent pass (a different model from the author)

Pre-flight: review record — added (this file); `web/help/` — n/a (test-only
seam, no behaviour change); `reference/` — n/a; `README.md` — n/a; `en.json`
— n/a; follow-up — residual drainers noted below, kept on ut-docs#8065's
close-out.

## What shipped

- `internal/plugins/idle_sweep_fortest.go` (new): exported
  `var DisableIdleSweepForTest bool`. It follows the `SharedCompileCacheForTest`
  pattern: a var, not a setter, so `guard-deadcode-baseline.sh` does not flag
  it as unreachable.
- `internal/plugins/wasm_runtime.go`: when the var is true, `NewWasmRuntime`
  sets `idleSweep` to 0. `startIdleSweep` already returns on `every <= 0`
  before `wg.Add`, so a Sync starts no sweeper goroutine. Sync's own
  `CloseIdle` on reload is unchanged, and production never sets the var.
- `internal/pages/main_test.go`: TestMain sets the var before `m.Run` and
  clears it afterwards. The ~74 `plugins.Init` calls in this package that
  never close their runtime no longer leak one 60 s ticker goroutine per
  Sync. Those goroutines read the clock while tests write `time.Local`. That
  produced the 6 `DATA RACE` reports, and later the segfault, in
  `go test -race ./internal/pages/`.
- `internal/plugins/idle_sweep_fortest_test.go` (new):
  - `TestDisableIdleSweepForTest_NoSweeper_8065` checks three things:
    - production keeps its 60 s sweep;
    - with the seam set, `idleSweep` is 0;
    - `startIdleSweep` adds nothing to `wg`.
  - `TestDisableIdleSweepForTest_OnlySetFromTests` is a repo scan. Only
    `_test.go` files may name the var, apart from its declaring file and
    exactly one read in `internal/plugins/wasm_runtime.go`.

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | Nit | The scan's allow-list matched by basename, so any `wasm_runtime.go` was exempt, and so was an assignment inside the real one. | **Fixed**: matching now uses the repo-relative path. `wasm_runtime.go` must name the var exactly once and never assign it. |
| 2 | Nit | The NoSweeper test started a would-be sweeper on `context.Background()`. On a regression, that goroutine would leak for the rest of the binary. | **Fixed**: it now uses a cancellable ctx with `t.Cleanup(cancel)`. |
| 3 | Info (residual) | Unclosed `plugins.Init` runtimes in `internal/pages` still keep event-queue drainers and open plugin DBs. The drainers block on a channel and read no clock, so they are not the race the card reported. If a `-race` crash recurs, close the Manager in a shared helper. | Noted on the card. |
| 4 | Info | Coverage. Only `NewWasmRuntime` builds a `WasmRuntime`. `NewWasmRuntimeWithCache`, `plugins.Init` and `dry_ask.go` all go through it, so every sweeper is covered. | OK |

The reviewer's mutation check: with the `idleSweep = 0` line removed, the
NoSweeper test fails ("with the seam idleSweep = 1m0s, want 0").

## Verification

- TDD: the NoSweeper test failed before the `NewWasmRuntime` change and
  passes after it.
- `go test -count=1 -timeout 45m ./internal/plugins/`: ok (1052 s, plain).
- `go test -race -count=1 -run 'IdleSweep|SharedCompileCache' ./internal/plugins/`: ok.
- After the nit fixes: `go test -count=1 -run 'TestDisableIdleSweepForTest|TestSharedCompileCacheForTest' ./internal/plugins/`: ok.
- `gofmt -l`, `go vet` on both packages: clean. `guard-data-access`,
  `guard-fixed-dates` and `guard-core-neutral`: pass.
  `guard-deadcode-baseline.sh` could not run locally: the pinned deadcode
  binary was built with go1.26 and the module needs go1.27. CI runs it. The
  diff adds a var and no func.
- The card's AC run, `GOTRACEBACK=crash go test -race -count=1 ./internal/pages/`
  (~40 min), runs on this branch. Its result goes in the card's close-out
  comment.
