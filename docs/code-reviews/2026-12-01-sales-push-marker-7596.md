# Review: replica sales push survives a clock step back (ut-docs#7596, FS-1)

- **Change**: branch `fix/7596-sales-push-marker`. The replica's push queue is
  now "own completed sales not yet accepted by the main till", kept in a new
  side table `sales_pushed` (migration `136_sales_pushed.sql`). Before, the
  queue was "sales after the `created_at|id` cursor". Docs: ut-docs branch
  `docs/7596-sales-push-marker` (`architecture/lan-sync.md`,
  `reference/contracts/pos-lan-sync-journal.md` 1.13.4).
- **Pipeline**: BA, Architect and Tester ran on Opus 5.5, Dev on Sonnet 5.5,
  each as a separate subagent. **Review round 1**: Fable 5.2, independent,
  with the TDD claim re-verified. **Round 2** (scoped to the fixes, because
  round 1 found a data-loss issue): Opus 5.5.
- **Pre-flight**: till user-visible behaviour: n/a. Nothing on screen changes
  and the queue chip reads the same count. The new Problem
  `sync.clock_stepped_back` is English log text, like
  `sync.push_sale_too_large`, so it adds no `en.json` or `en.meta.json` key.
  `web/help/`: n/a. `reference/` and architecture: updated (lan-sync.md, the
  journal contract 1.13.4 with a changelog row). `docs/data-model.md`:
  updated. ADR: n/a (no new cross-cutting decision; ADR-0065 mentions the
  cursor only as history). README: n/a. Migration: new file, checksum
  pinned. Follow-ups: #7614.

## What shipped

| Item | Change |
|---|---|
| `internal/db/migrations/136_sales_pushed.sql` | `sales_pushed(sale_id PK, pushed_at) WITHOUT ROWID`, no FK to `sales`. Adds a partial index `idx_sales_own_completed`. The backfill marks own completed sales that sort at or before the stored `sync.push_cursor` **and** whose rowid is no later than the cursor sale's, so sales already stranded behind today's cursor stay queued. |
| `internal/data` | `UnpushedLocalSales`, `CountUnpushedLocalSales` and `MarkSalesPushed` replace `LocalSalesSince` and `CountLocalSalesSince`. `SalesOutsideAnyZ` reads the markers instead of the cursor. `sales_pushed` is in `nonAdminTables`. Marker writes never touch `sales`, so the mirror trigger does not fire and `sync_status` is unchanged. |
| Push tick (`sync_sales.go`, `sync_push_halving.go`) | Once a sub-batch is accepted (HTTP 200), its settled sales are marked. `sync.push_cursor` is still written, but only as a high-water mark that never moves back. The rekick checks for sent-but-unsettled sales. The `sync.clock_stepped_back` Problem opens when a queued sale is stamped more than 5 s before the high-water mark. It resolves on a fully accepted tick with no back-dated sale, and on promote or leave. |
| Queue-depth readers | The status chip, the sync admin page, the 413 hold, the rejoin pre-check, the D3b stock gate, the link report and promote all go through the same marker count. |
| Join (`internal/db/replica.go`, `join_snapshot.go`) | `ApplyReplicaIdentity` marks every own sale already in the snapshot. The redacted join snapshot empties `sales_pushed`. |
| Rejoin replay (`rejoin_replay.go`) | Selects unsent sales by marker. It never marks (see F1). |

## Findings

### Round 1 (Fable 5.2)

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| F1 | should-fix (data loss) | `rejoin_replay.go` `onAccepted` | The rejoin replay marked sales that the *new* main till accepted in the *old* DB. A join that then fails (snapshot 500, staging, last pass) keeps the old DB and the old main till, so the queue shows 0 and the old main till never receives those sales. A probe showed unsent going 1 → 0. | **fixed**: the replay passes `nil` again. Regression test `TestRejoinFailedAfterReplayKeepsSalesQueued_7596` was red ("unsent 2 -> 0") and is now green. `rejoin_replay_413_5428_test.go` again asserts "unsent unchanged". |
| F2 | should-fix (perf) | `pos_repo.go` `UnpushedLocalSales` / `CountUnpushedLocalSales` | Anti-join over every own sale. Measured 1.07 s for the count at 500k sales (C SQLite), against 0 ms for the cursor query. Checkout is not blocked (WAL, push loop only). | **deferred → #7614** with the numbers and two design options |
| F3 | should-fix (low) | `sync_sales.go` | The clock-step Problem never closed on a till that stays a replica, so later step-backs went unreported. | **fixed**. Test `…ProblemResolvesWhenClockRecovers_7596` was red and is now green, and it also covers a second step back being reported. |
| F4 | nit (pre-existing) | `sync_sales.go` settle cutoff | A future-stamped sale is re-sent every tick until the clock catches up. | **deferred → #7614** |
| F5 | nit | comments | Stale "cursor" comments in `sync_sales.go`, `sync_api.go` and `rejoin_replay.go`. | **fixed** |
| F6 | nit | — | This review record was missing. | **fixed** (this file) |

Round 1 also checked these and found them correct: the backfill edge cursors
(empty, bare join seed, `|id`, garbage, all matching the old query), marking
only after a 200 and only for settled ids, concurrent sale completion, no
write to `sales`, join order (migrate, then identity), promote, SQL
placement, and no file writes or path issues.

### Round 2 (Opus 5.5, scoped to the F1/F3/F5 fixes)

Verdict: **ship**. F1 is closed. The only marking path is the normal push tick, after a 200 from the main till this replica is joined to. The replay passes `nil` on both passes. On a successful join, `ApplyReplicaIdentity` marks the snapshot's own sales, and the replayed sales come back with this till's id. F3 resolves only at the end of a fully accepted tick: partial ticks, 413 holds, transport errors and empty batches all return before it. In a scratch copy, reverting the three fixed files makes all four tests fail.

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| N1 | low (noise, no data risk) | `sync_sales.go` resolve | While a future-stamped sale (the F4 case) is still queued and the clock is still behind, a tick whose batch holds only that sale resolves the Problem. The next back-dated sale reopens it, so it flaps for the whole offset. Shown with a probe. Suggested guard: resolve only once `now >= high-water - settle`. | **deferred → #7614** (with F4, which removes its cause) |

## Accepted limitations

- **Upgrade**: a sale stranded *before* this release behind an earlier cursor
  position that the cursor has since passed cannot be told apart from a
  pushed one. The migration marks it, so it stays unsent. This is no worse
  than `main`, which never sent it either. Also noted in the contract
  changelog.
- A sale that the main till accepted within 5 s before a clock step back
  stays queued, and is re-sent and counted, until the clock passes its stamp
  (AC5 settle window). Re-sending is idempotent by sale id. #7614 item 2
  removes this.
- No-sale opens, cleared baskets and the day-close push still use created_at
  cursors: #7614 items 3–4, after #7599.

## Verification

- **TDD**: on `main` (c4b2215e) the AC1 scenario fails with
  `stranded sale B: queue depth = 0, want 1` / `primary=1, want 2`. Dev
  recorded this, and the round-1 reviewer re-verified it independently from
  a temporary file using the old API. It passes on the branch.
- **Tester** (separate agent): ran 15 deliberate breaks in a throwaway copy,
  and at least one test caught each one. The breaks covered: old cursor
  selection, the migration's rowid/id/bare-cursor/`till_id` rules, no
  marking at join, the settle cutoff, rekick, the Problem, the promote count
  and the D3b gate. The Tester added
  `sync_stock_gate_7596_test.go` (an unpushed back-dated sale keeps D3b
  off). It found no UI change and looked at no screens.
- **Gate**: `gofmt`, `go build ./...`, `go vet` and `golangci-lint` all
  clean (0 issues). The full `go test ./... -count=1` passed on the WIP
  snapshot. After the fixes, `internal/db/...`, `internal/data/...` and
  `internal/pages/...` passed again. These guards exit 0: data-access,
  fixed-dates, card-data-schema, migration-version-collision,
  sales-mirror-isolation, price-history-sync, i18n, i18n-meta, core-neutral,
  mail-addresses, kiosk-engine, compliance-claims.

## Verdict

Ship. Round 1 said "ship after fixes"; F1, F3, F5 and F6 are fixed, and F2
and F4 are on #7614.
