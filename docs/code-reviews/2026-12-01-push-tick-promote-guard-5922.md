# Review: push tick guarded after promote (ut-docs#5922, PR #2791)

Branch `fix/5922-replica-loop-promote-race`, main merged in 2026-12-01 (main had
moved the push model to DB marks, ut-docs#7596, and added a plugin-records step).

## Change
- Each push step (sales, no-sales, plugin records, cleared baskets, closes)
  re-checks `stillReplica` before it POSTs and stops the tick on a promote.
- Bookkeeping goes through guarded writes (`SetIfReplica` / `MarkSalesPushedIfReplica`):
  sales-pushed marks + cursor + contact stamp + held sale in one transaction.
- `holdOversizedSale` returns before it raises the Problem.
- Decision (owner 2026-11-28): no reconciliation of sales the old main accepted.

## Tester (independent, Sonnet) — PASS
gofmt, build, vet, golangci-lint 0 issues; full non-race pages/data/settings/discovery
green; 13 mutations: 10 killed, 3 survive (stop-the-tick return after no-sales /
plugin stamp refusal / ignoring ErrNotReplica from postSalesHalving; the next step's
own pre-POST check covers them: low coverage gap). `guard-never-register` fails on
files not in this diff (pre-existing). Docs defects found and fixed.

## Reviewer (independent, Opus) — OK to commit
1. Low, FIXED: `MarkSalesPushedIfReplica` returned nil before the guard on an empty
   write, so later sub-batches kept POSTing after a promote. Guard now always runs;
   test `TestMarkSalesPushedIfReplica_EmptyWriteStillGuards_5922` failed first.
2. Low, DOCUMENTED: a 413 split retry can send several requests (sales step up to 16
   per tick) after a promote; lan-sync.md states it.
3. Low, open: `stillReplica` is false on a DB error, so a transient error logs as a
   promote and skips one tick; next tick retries. No data harm.
4. Nit, accepted: `warnIfClockSteppedBack` runs before the re-check; tiny window.
5. Nit, accepted: the settings upsert SQL is repeated in the data layer by design
   (same transaction as `sales_pushed`).

## Accepted residual windows
A promote after a step's pre-POST check still lets that request reach the old main;
plugin-records outbox rows are settled regardless (only stamps guarded); a promote
during a guarded transaction is serialised by `_txlock=immediate`.
Pre-flight: walked reviewer/PREFLIGHT.md; guards in the gate run clean.
