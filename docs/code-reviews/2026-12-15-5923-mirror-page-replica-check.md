# Code review: sales-mirror page apply refuses after a promote (ut-docs#5923)

- Date: 2026-12-15
- Repo / branch: universal-till, `fix/5923-mirror-page-replica-check` (uncommitted diff, 7 files +52 / -2, plus 2 new test files); ut-docs `docs/5923-mirror-page-replica-check` (design-5074 reference, +5 lines)
- Built by: Sonnet. Design: `temp/5923-mirror-replica/design.md` (BA + Architect)
- Reviewer: Opus 5.5 (independent, different from the Sonnet author). Read the diff cold; no source file in the main tree edited, nothing committed; `internal/pages` tests not run (a Tester ran them in parallel)

Pre-flight: help topic n/a (no UI, no string); reference: ut-docs reference/design-5074-mirror-sales-to-replicas.md §9.2 + §12 (ut-docs PR, same card); README n/a; en.json/en.meta.json n/a (no keys); mirrors/ADR n/a (reuses the #5896/#5903/#5922 in-tx guard); review record: this file. Deferred: M1 + L1 + L2 → ut-docs#8293; L3/L4 (race-test hook diagnostics) and the surviving Tester mutant d (check order before the cursor check is unpinned) accepted as Low.

## What shipped

A promote (`ClearReplicaIdentity`) deleted `sync.*` but left `mirror_state` alone, so a sales-copy page fetched before the promote and applied after it still passed the epoch/cursor check. It could add old-main sales to the copy after adoption, flip an adopted sale to voided, or move the Z floor.

- `internal/data/sales_mirror_repo_copy.go`: `ApplyFeedPage` and `ApplyStatePage` call `requireReplica(ctx, tx)` right after `BeginTx`, before `readMirrorState`. A blank or whitespace `sync.primary_url` gives `ErrNotReplica`, nothing written. Doc comments updated.
- `internal/data/settings_repo.go`: `ClearReplicaIdentity` doc comment lists the two applies among the in-tx re-checks.
- `internal/pages/sync_sales_mirror_pull.go`: `feedPage`/`statePage` handle `ErrNotReplica` before the `ErrMirrorCursorMoved` branches through the new `promoted()`: Info log, `State = "off"`, `errSalesMirrorStop` (no `fail()`, no `StartResync`, no retry).
- Tests: `internal/data/sales_mirror_replica_guard_5923_test.go` (feed page: cleared and whitespace; state page: first and continuing page; full `mirror_*` snapshot unchanged). `internal/pages/sales_mirror_promote_race_5923_test.go` (harness hook `onCopyRequest` runs the real promote inside M's handler, so it commits between B's fetch and B's apply; feed and state cases). Fixtures that apply pages now set `sync.primary_url` (`setReplica5923`).
- ut-docs `reference/design-5074-mirror-sales-to-replicas.md`: a §9.2 bullet and a failure-table row.

## Correctness

- **Serialisation holds.** `internal/db/db.go:167` opens every till DB with `_txlock=immediate`, so both the apply and `clearReplicaIdentity` start with `BEGIN IMMEDIATE`. Whoever takes the write lock first commits first; the apply's read of `sync.primary_url` happens after it holds the lock, so it sees either the pre-promote row (page commits before the promote, adopted normally) or the deleted row (refused). No interleaving lets a page commit after the promote. Test fixtures use `db.Open` too, so they run the same mode.
- **Puller.** The refusal maps to `errSalesMirrorStop`, which `tick` (`sync_sales_mirror_pull.go:231-235`) returns on without `fail()`. Later ticks return at `primary == ""` (:183) and leave the status at "off". No spin, no further request in that tick.
- **Only callers.** `ApplyFeedPage`/`ApplyStatePage` are called only from the puller in non-test code; the test callers outside `internal/data` (`promote_second_own_late_5808_test.go`, `sales_mirror_scenarios_test.go`) run on harness tills that have `sync.primary_url`, as the design noted.

## Findings

0 High, 1 Medium, 5 Low.

### Medium

**M1. `bounds()` can still delete copy rows after a promote, outside any replica check** (`sync_sales_mirror_pull.go:484`, `:498`, `:527`; `PruneCopyBefore`, `sales_mirror_repo_copy.go:595`).
Scenario: a tick applies the page that takes `appliedSince` to 1,000+ (committed before the promote), the promote commits, then the forced `bounds(ctx, true)` runs while `adoptSalesMirrorOnPromote` is adopting in 500-row batches. If the copy is over its disk budget, `PruneCopyBefore` drops the oldest whole day, which can include sales not yet adopted: they never reach the promoted till's record. The tick-start `bounds(ctx, false)` has the same, shorter window. Same class as this card, pre-existing, and listed in the design as non-goal 1, so not a blocker here. Fix is small: an `IsReplica` gate at the top of `bounds` (or `requireReplica` in a tx around `PruneCopyBefore`).
Status: accepted for this card; needs its own Backlog card (design non-goal 1) before this PR merges.

### Low

**L1. Other bookkeeping writes after a promote** (`checkVersion` → `SetPaused`, :326/:333; 410 → `StartResync`, :354/:413). A promote landing between fetch and these writes `paused_reason` or `resync_*` into `mirror_state` on the promoted till. Nothing in adoption or Z reads them; a later re-join to any main re-syncs by epoch. Harmless; noted so the bounds card can gate these too.
Status: accepted.

**L2. Status after `promoted()` keeps the last `HeadSeq` and any earlier `LastError`** (`sync_sales_mirror_pull.go:449-452`). `Status()` then reports a non-zero `Lag` (HeadSeq − Cursor) on a till that is now main, and a stale error from an earlier failed tick stays visible. Cosmetic (diagnostics JSON only). Suggest `s.HeadSeq, s.LastError = 0, ""` in `promoted()`.
Status: open, small.

**L3. `t.Fatalf` on the HTTP server goroutine in the race test** (`sales_mirror_promote_race_5923_test.go`, hook calls `promote(t, b)` and `dump5923(t, …)`, both `t.Fatalf` on failure). `FailNow` from a non-test goroutine only exits that goroutine, so a promote failure shows up as a confusing "main till unreachable"/hang rather than the real message. Use `t.Errorf` + a captured error, or record the error and check it after `shop.pull(b)`.
Status: open, nit.

**L4. The race test does not assert which route the hook fired on, nor the "no Warn/WarnProblemf" part of AC4.** The state case relies on the explicit `StartResync` to make the first request `/state`; asserting `r.URL.Path` in the hook would pin it. `dump5923` also skips `rows.Err()`. The data test already covers every `mirror_*` table, so the gap is small.
Status: open, nit.

**L5. Doc: §9.2 still describes step 1 "Final drain" as if it runs, and the new bullet says the copy is "frozen from the promote commit on"** (ut-docs `reference/design-5074-mirror-sales-to-replicas.md:461`, `:474`). The design brief asked to say the final drain is not implemented; the diff leaves that out, and M1 means bounds can still trim the frozen copy. Suggest adding "(not implemented: the copy freezes at the promote commit, ut-docs#5923)" to step 1 and "no page is applied" instead of "frozen" until M1 lands.
Status: open, one-line doc edit.

Nit (not counted): `replicaCopy5923` sets `sync.primary_url` again although `openMirrorRepoDB` now does.

## Rule check (repo CLAUDE.md)

| Rule | Result |
|---|---|
| Repository pattern | Pass. New SQL only in `internal/data` and tests; `guard-data-access.sh` green |
| Fixed dates in tests | Pass. `sale5923` derives from `time.Now()`; `guard-fixed-dates.sh` green |
| No new user-facing strings | Pass. Only a log line; status reuses "off"; no `en.json` key; `guard-i18n.sh` green |
| Core neutrality | Pass. `guard-core-neutral.sh` green |
| Offline-first | Pass. No new blocker; the pull just stops |
| Docs / help | ut-docs reference updated (see L5); `web/help/` n/a (no merchant-visible change); contract `pos-lan-sales-mirror.md` unchanged, wire format unchanged |

## Extra verification (done by me, in a throwaway worktree)

- `git worktree add --detach <scratch>/wt HEAD`, applied the diff and the two new test files there; main tree untouched.
- `go test -count=1 -run '5923|5777|ApplyMirror|SalesMirror' ./internal/data/`: pass.
- TDD re-check: removed both `requireReplica` blocks in the worktree copy only, `go test -run 5923 ./internal/data/` fails 4/4 with `err = <nil>, want ErrNotReplica` (guard_5923_test.go:112, :112, :131, :154), as the Dev claimed; restored, passes.
- Pages race test: not run (Tester's lane). By reasoning it is a real interleave: the hook runs inside M's handler before M serves, so B's fetch is in flight while the promote commits and B's apply comes after. Without the data guard the page commits (dump differs); without the puller branch `fail()` sets `LastError` (assertion fails), so both halves are pinned.
- `gofmt -l internal/data internal/pages`: clean. `go vet ./internal/data ./internal/pages`: clean.

Not verified by me: `internal/pages` package run, golangci-lint, a real two-till handover.

## Verdict

Approve. No High. L2 to L5 are small and worth doing before the commit. M1 is pre-existing and out of this card's scope, but it is the same race class: file its Backlog card (design non-goal 1) before merging.

## Tester (independent Sonnet, run alongside this review)

PASS. Targeted `go test -race` for internal/data (5923/5777/5807/mirror) and internal/pages (SalesMirror/5923/Promote) are green; `guard-fixed-dates.sh` is clean and `gofmt` is empty. Mutants: dropping `requireReplica` from either apply is caught by the data refusal tests and by `TestSalesMirrorPromoteRace_5923`. Routing `ErrNotReplica` to `p.fail` is caught (LastError asserted empty). Moving the check after `readMirrorState` survives (accepted Low, see Pre-flight). No browser run: backend-only, with no template, string or UI.
