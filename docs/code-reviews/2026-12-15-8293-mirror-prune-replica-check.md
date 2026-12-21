# Code review: sales-mirror prune, pause and resync refuse after a promote (ut-docs#8293)

- Date: 2026-12-15
- Repo / branch: universal-till, `fix/8293-mirror-prune-replica-check` (PR #3068: 3 production files, 2 new test files, 1 extended test, docs-shots manifest); ut-docs `docs/8293-mirror-prune-replica-check` (PR #8296, design-5074 reference §9.2 + §12)
- Built by: Sonnet (Dev), Tester PASS with one test-strength nit (fixed in `23b5bc93`: the `window` subtest now sets a 30-day window so `bounds` would really prune)
- Reviewer: Opus 5.5 (independent, different from the Sonnet author), fresh context, detached worktree; nothing in the main tree edited

Pre-flight: help topic n/a (background puller only, no UI or string; docs-shots `manifest.json` refreshed with no pixel change); reference: ut-docs reference/design-5074-mirror-sales-to-replicas.md §9.2 + §12 (ut-docs#8296, same card); README n/a; en.json/en.meta.json n/a (no keys); mirrors/ADR n/a (reuses the #5923 in-tx `requireReplica` guard); review record: this file. Deferred: none (nits accepted below).

## What shipped

Follow-up to the #5923 review's M1/L1/L2. After a promote, the mirror puller could still prune the sales copy (window, budget, low-disk), write `paused_reason` or start a re-sync before the adoption had run, so it could drop copied sales the adoption had not yet adopted.

- `internal/data/sales_mirror_repo_copy.go`: `PruneCopyBefore` (each DELETE chunk, the arrivals delete and the closes delete), `SetPaused` and `StartResync` run through `onReplica`, which does `requireReplica` and the write in one transaction. After a promote they return `ErrNotReplica` and write nothing.
- `internal/pages/sync_sales_mirror_pull.go`: `bounds()`, `checkVersion` and the 410/cursor re-sync paths treat `ErrNotReplica` as "promoted": `promoted()`, status off, `errSalesMirrorStop` / `salesMirrorStopPromoted`, no `fail()`, no retry. `promoted()` also clears `HeadSeq` and `LastError` (old L2).
- `internal/data/settings_repo.go`: `ClearReplicaIdentity` doc comment lists the new in-tx re-checks.
- Tests: `internal/data/sales_mirror_bookkeeping_replica_8293_test.go`, `internal/pages/sales_mirror_bounds_promote_8293_test.go` (window, budget and low-disk `bounds` after a promote keep all 1,300 copied sales adoptable; `checkVersion` and the 410 race), `TestSalesMirrorPromoteRace_5923` also checks `Lag`/`HeadSeq` are 0.

## Correctness

- **No check/write gap.** The till DB opens with `_txlock=immediate`, so `requireReplica` reads `sync.primary_url` under the write lock in the same transaction as the write. Chunks committed before the promote were legitimately out of window while the till was still a replica.
- **Error matching.** `ErrNotReplica` is returned unwrapped and matched with `errors.Is` everywhere; other DB errors (busy, read failure) stay on the warn/`fail()` path.
- **No unguarded copy write left.** Every `putMirrorState` caller and every INSERT/DELETE on `mirror_*` is inside the #5923-guarded applies or `onReplica`. `MarkOwnLateArrivals`/`ClearOwnArrivals` are run by the promote itself and correctly unguarded.
- **No false "promoted" on a real replica:** the same read the page apply guard on `main` already depends on.

## Findings

0 High, 1 Medium, 1 Low, 2 nits.

- **M1. Design doc not updated** (reviewer read only the code PR). Already handled: ut-docs#8296 adds the §9.2 sentence and a §12 failure row, merged with this PR. Status: fixed (paired PR).
- **L1. Review record missing.** Status: fixed (this file).
- **N1. The 4-line `ErrNotReplica → promoted()` block repeats in `bounds` (`sync_sales_mirror_pull.go` :508, :526, :559, :569).** A helper would be tidier; the `_8293` bounds tests cover each mode. Status: accepted.
- **N2. Pre-existing: `checkVersion` ignores a non-`ErrNotReplica` `SetPaused(version_wait)` error (:331).** The tick still stops via `errSalesMirrorStop`; diagnostics only. Status: accepted, not from this diff.

## Rule check (repo CLAUDE.md)

| Rule | Result |
|---|---|
| Repository pattern | Pass: SQL only in `internal/data` and tests; `guard-data-access.sh` green |
| Fixed dates in tests | Pass: `guard-fixed-dates.sh` green |
| Strings / i18n | Pass: no new user-facing string |
| Migrations | n/a: none |
| Offline-first | Pass: the pull just stops; no blocker |
| Recurring bugs (MkdirAll, cwd paths) | n/a: no file writes or paths |

## Extra verification

- Reviewer: `go build ./...`, `go vet`, `gofmt -l internal` clean; `go test -race ./internal/data/` and `go test -race ./internal/pages/ -run 'SalesMirror|Mirror'` pass.
- TDD re-check (reviewer, worktree): with the 3 production files from `origin/main` (plus a const shim), all `_8293` data tests fail (`n=1, err=nil`; `err=nil`), every `bounds` subtest fails (window/budget `""`, low-disk `"low_disk"`), and the copy-unchanged assertion fails on window ("a prune or pause flag was written"). The `_5923` race tests fail on `HeadSeq=4`. Restored: all pass.
- Orchestrator: the `window` subtest passes on the branch after the nit fix.
- CI on the pre-nit head `d2f1144a`: every check green.

## Verdict

Merge, with ut-docs#8296.
