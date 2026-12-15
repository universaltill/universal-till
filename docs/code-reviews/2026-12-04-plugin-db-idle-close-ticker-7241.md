# Review: plugin databases close when idle without a reload (ut-docs#7241)

**Card:** ut-docs#7241, line "idle-close ticker" (small item from the slice B
review, `2026-11-28-plugin-sqlite-slice-b-3157.md`). Part of the card; its
other lines stay open.

**Problem:** `plugindb.Manager.CloseIdle` ran only at the top of
`WasmRuntime.Sync`, which runs on a plugin reload. A till that never reloads
kept a store used once open for good (connection and file descriptors).

**What shipped:** `WasmRuntime.startIdleSweep` starts one goroutine per Sync
generation on `schedCtx` (stopped by the next Sync and by `Close`, counted in
`w.wg` like the schedule tickers). Every `pluginDBIdleSweep` (60 s) it calls
`DataManager().CloseIdle(pluginDBMaxIdle)` (60 s, unchanged). Sync's own
immediate `CloseIdle` stays. No
guest-visible change, no ABI or contract change, so no docs-first PR.

**Test first:** `TestIdleSweepClosesIdleStoreWithoutReload_7241`: one Sync,
a store opened after it, closed by the sweeper (probed with
`Store.Checkpoint` → `ErrClosed`, spaced 200 ms apart because a probe marks
the store used) with no second Sync; after a
bounded `Close`, a newly opened store stays open. Red before the fix ("idle
store still open 1 after the sweep interval, no reload needed"), green after.

Pre-flight: go build ./..., go vet and gofmt on the touched packages, golangci-lint on internal/plugins and internal/db (0 issues), guard-data-access and guard-fixed-dates green; go test -race -count=3 -run IdleSweep ./internal/plugins, go test ./internal/db/plugindb, and the full go test ./internal/plugins (1779 pass, 1257 s, no -race) on the branch.

## Tester (Opus 5.5) — PASS
Mutations, each restored: no `startIdleSweep` call → fails at the open-count
check; no `ctx.Done` return, or sweeper on `context.Background()` → hung on an
unbounded `Close` (fixed below: the test now bounds `Close` to 2 s and the
after-Close check fails cleanly). No double close: `CloseIdle` claims each
store under the manager lock.

## Review (Opus 5.5; author Sonnet 5.5) — approve after fixes

| # | Severity | Finding | Outcome |
|---|---|---|---|
| 1 | medium (test) | The store was opened before `Sync`; Sync's own `CloseIdle` (30 ms max age in the test) could close it under CI load, so the test could pass with no sweeper. | **Fixed**: opened after `Sync`, with an `OpenCount()==1` check right after. |
| T1 | low (test) | An uncancelled sweeper made the test hang on `Close`, not fail. | **Fixed**: `Close` with a 2 s context. |
| 2 | low | Tests that `Sync` without `Close` leave a 60 s sweeper per runtime in the test binary (as the schedule tickers already do). Harmless: it only closes stores idle 60 s; `claim()` skips stores in use. | Accepted. |
| 3 | low | The `Open` fast path now meets `CloseIdle` every 60 s, not only on reload. R4's mitigation holds (`acquire` returns `ErrClosed` before the statement; `retryClosedStore` reopens once). A plugin used every 60–120 s pays a reopen each time. | Accepted; measure on a Pi before changing `pluginDBMaxIdle`. |
| 4 | low | `WaitGroup` reuse after a timed-out `Close` then a `Sync` could panic. | Pre-existing pattern (drainers); not a regression. |
| 5 | nit | A panic in `CloseIdle` stops the sweeper until the next Sync. | Accepted (logged via `RecoverAndLog`). |

**CI round 1:** `desktop-shell`'s deadcode guard failed on a test-only
`plugindb.Manager.OpenCount`. Removed; the test probes through the exported
`Store.Checkpoint` instead. Re-verified: `-race -count=3` green; with the
`startIdleSweep` call removed the test fails at the close wait.

No CLAUDE.md rule touched (no SQL outside data/db, no fixed dates, no UI).
