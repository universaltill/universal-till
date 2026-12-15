# 2026-12-02 — sync: additional tills send again what a main-till restore lost (ut-docs#7598, slice 1)

Pre-flight: till user-visible behaviour: n/a while `sync.journal_epoch.enabled` is off by default, so no `web/help/` topic and no screenshots (deferred → F5, the flag-flip card; `web/help/img/manifest.json` carries only the docs-shots surface hash, commit trailer `Docs-Shots-Unchanged: true`); `en.json`: 2 keys added with `web/i18n-meta/en.meta.json` entries (English only); `docs/data-model.md`: updated (`sales_pushed` note); README: n/a (no claim changed); ADR: new ADR-0239 + ADR-0011 status note + `adr/README.md` index, contract `pos-lan-sync-journal.md` 1.15.0 and `architecture/lan-sync.md` in ut-docs branch `docs/7598-journal-epoch`; migration: none; settings registry: n/a (not an agent/remote-writable key); review record: here; follow-ups: F1–F7 below, to be filed as cards.

## What shipped

Branch `fix/7598-main-restore-resend` (universal-till), `docs/7598-journal-epoch` (ut-docs).

- **Main till.** The boot number jump after a restore (`JumpNumbersAfterRestore`) writes a new `sync.journal_epoch` and `sync.journal_epoch_cut` (last activity in the backup, clamped to the restore time; `1970-01-01T00:00:00Z` for an empty backup) in the jump's transaction. `db.RestoreDropKeys` drops the backup's own epoch and cut. With `sync.journal_epoch.enabled` = `1` the main till adds `journal_epoch` / `journal_epoch_cut` to `GET /api/sync/ping` and to the `POST /api/sync/sales` 200.
- **Additional till.** On an epoch it has not stored (`sync.seen_journal_epoch`), `data.ApplyMainJournalEpoch` deletes the `sales_pushed` markers stamped from `cut − 24 h`, rewinds the no-sale and cleared-basket cursors (never forward) and stores the epoch, in one transaction guarded by `requireReplica` and a compare on the stored seen epoch. Problem `sync.main_restored_resending` until the queue is empty. No cut: store only. First sighting: only a cut within 14 days.
- **Join.** The snapshot carries the main till's epoch as the joiner's seen epoch and no `sync.journal_epoch*` key.

## Review (Fable 5.2, independent; author Sonnet)

Verdict: **approve with the fixes below applied** (uncommitted in the tree for the orchestrator).

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Medium | Tester's open item. `ApplyReplicaIdentity` stamped the snapshot's main-till sales (`till_id = ''`) as pushed at the join time, so a till that joined in the 24 h before the cut would send the main till's whole history back. Harmless by id, but the queue is oldest first: the till's own new sales wait behind the flood, and the Problem shows a huge count. The proposed "re-queue only sales with `created_at >= since`" is **unsafe** and was rejected: a sale made offline days earlier and pushed after the backup has an old `created_at` and would be lost. | **Fixed.** Join markers are stamped `db.JoinSnapshotPushedAt` (`0001-01-01T00:00:00Z`), below every re-queue point; nothing else reads `pushed_at`. Tests: `TestApplyReplicaIdentityMarksSnapshotSalesPushed` (new assertion; fails on the old stamp: "2 join-snapshot markers a main-till restore would re-queue"), `TestApplyMainJournalEpoch_KeepsJoinSnapshotMarkers_7598`. ADR-0239 §6, contract and `docs/data-model.md` updated. Tills joined before this ships keep join-time markers (transient, documented). |
| R2 | Medium | Two restores with no contact in between: a till that never saw the first restore's epoch acts only on the second cut. If the second backup was taken after the first restore, what it pushed between the first backup and `second cut − 24 h` stays lost. The deferred push sequence (a maximum) does not close this. | **Follow-up F7** (design: the main till keeps the earliest unacknowledged cut or an epoch history). Added to ADR-0239 "Residual loss". |
| R3 | Low | No-sale opens and cleared baskets rewind by creation time, sales by push time: a drawer open made more than 24 h before the cut but pushed after the backup (till offline that long) is not sent again. No money involved. | **Follow-up F7**; added to ADR-0239 "Residual loss". |
| R4 | Low | Migration 136 backfilled every earlier sale with the upgrade time as `pushed_at`: a till upgraded in the 24 h before the cut re-sends its whole history once (skipped by id). The migration is frozen. | Accepted; passes with time, and the flag is off by default. Documented in ADR-0239. |
| R5 | Low | The flag-off test decoded the response into a map, so it did not pin "byte-identical on the wire" for the sales 200, whose `data` changed from `map[string]int` to `map[string]any`. | **Fixed (test).** `TestFlagOffAdvertisesNoEpoch_7598` now compares the raw flag-off body with the 1.14.0 bytes. The ping's `data` was already a `map[string]any`; keys are sorted by `encoding/json` either way. |
| R6 | Info | `sync.journal_epoch.enabled` is a `sync.*` key, so `ClearReplicaIdentity` removes it on a till promoted to main: the switch is silently off on the new main till. | Accepted for slice 1 (dark, default off); F5 (default on) removes the question. Noted on F5. |
| R7 | Info | A hostile or broken main till can rotate epochs with an old cut and make a till re-send everything on each probe. | Accepted: the main till is authenticated (bearer, pinned TLS) and already trusted with the till's data; replay is skipped by id. Input is validated (epoch `[A-Za-z0-9-]{1,64}`, cut RFC3339, 4096-byte read limit); a cut before year 1 yields a cursor that sorts first, i.e. "from the beginning", nothing worse. |
| R8 | Info | The Problem is resolved by a push tick that finds the queue empty; a tick that read the queue just before the re-queue committed could resolve it a moment after it is raised. | Accepted: cosmetic, the re-send itself is unaffected. |

Checked and found correct:

- **Loss / double count.** Markers are compared by push time (the till's clock) against `cut − 24 h`; every writer of `pushed_at` stores RFC3339 UTC `Z`, so the string comparison is chronological. A push answered by the pre-restore main till cannot be marked after the epoch is applied (the restore restarts the main till). Sales marked in the same tick the 200 carried the new epoch are re-sent once and skipped by id. Re-sent rows land in the next Z as recorded late (ADR-0066); a closed Z is never changed.
- **Atomicity.** One transaction (`_txlock=immediate`): `requireReplica`, compare of the stored seen epoch, delete, cursor rewinds, seen epoch. A failure anywhere leaves markers, cursors and the seen epoch untouched; a promote that wins the lock gives `ErrNotReplica` and nothing written. Cached settings are invalidated after the commit.
- **Join / promote / demote.** Join: seen = the main till's epoch. Promote: `sync.%` cleared, the Problem resolved in `resolveReplicaSyncProblems`; `SalesOutsideAnyZ` counts re-queued sales not yet re-sent as "never accepted", which is the truth. A new main till without a cut re-queues nothing.
- **CLAUDE.md.** SQL only in `internal/data` and `internal/db`; no migration added or edited; no fixed date inside the 60-day window; both `en.json` keys have meta; no compliance or competitor wording; no new route.

## Tester's evidence (summary)

- 18 mutants in a throwaway copy; 17 killed by the mapped test, 1 survived (`TestSameEpochDoesNotRequeue_7598` passed without the same-epoch check because it never restored). The Tester extended that test (restore, drain, probe again with the same epoch); it now kills the mutant.
- AC map: AC1/AC9/AC11 `TestMainRestoreReplicaResendsSalesAfterBackup_7598`, AC2 `TestSameEpochDoesNotRequeue_7598`, AC3 `TestOlderMainWithoutEpochDoesNothing_7598`, AC4 `TestRestoreDropsJournalEpoch_7598` + `TestJoinSnapshotRedactsJournalEpoch_7598`, AC5 `TestRequeueAndSeenEpochCommitTogether_7598`, AC6 `TestFirstSightingRequeuesOnlyRecentCut_7598`, AC7 `TestNoSaleAndClearedBasketCursorsRewound_7598`, AC8 `TestFlagOffAdvertisesNoEpoch_7598`, AC10 `TestCutClampedToRestoredAt_7598`.
- Wording fix in `backoffice.problems.main_restored_resending.next` ("end-of-day report", the UI's term).
- No driven two-process run: no multi-till harness exists. `newMirrorShop` runs the real handlers, push tick, probe and jump over TLS with bearer auth on separate migrated databases. Not covered: a real backup file with a process restart, the fleetlink probe-before-redial timing, the 1 s rekick timer, the 30 s polling recheck.
- `TestSetupGBJoin_AutoInstallsEligibleTaxPlugin` fails under `-race` on clean `983c803f` too (pre-existing, unrelated).

## Verification (reviewer, personal)

- TDD claims re-checked in a throwaway worktree (removed after): no marker delete → `TestApplyMainJournalEpoch_RequeuesSinceAndStoresSeen_7598` fails; jump writes no cut → the three jump tests fail; old join stamp → the new join assertion fails.
- After the fixes: `go test -race -run 7598 ./internal/data ./internal/problemclass` ok; `go test -race -run '7598|ApplyReplicaIdentity|JoinSnapshotRedact' ./internal/db` ok (384 s); `go test -race -run '7598|SalesPush|SyncPush|ProbeLink|Promot' ./internal/pages` ok (114 s); `go build ./...` ok; `gofmt -l` clean; `go vet` clean; `golangci-lint run` on data, db, pages, problemclass: 0 issues.
- Guards re-run: data-access, i18n, i18n-meta, fixed-dates, core-neutral, docs-shots: pass.
- Not run here: the full `go test ./...` and the whole `ci.yml` guard sweep (Dev ran them before the review fixes; the fixes touch `internal/db/replica.go`, three test files and one doc).

## Deferred (cards to file)

- F1 push sequence with the per-till maximum frozen at the restore boot.
- F2 fleetlink `Hello` carries the epoch.
- F3 re-queue when a till paired after the backup is paired again.
- F4 close push cursor and plugin record outbox rewind.
- F5 switch on by default, with the Backups and Multiple tills help topics; decide whether the switch survives a promote (R6).
- F6 main-side Problem for additional tills too old to act.
- F7 a till that missed an epoch (R2); push markers for no-sale opens and cleared baskets (R3).
