# Review: verified pre-migration snapshot (ut-docs#8150, epic ut-docs#8149, T1)

- **Date:** 2026-12-13 — routine `:41` (`lane:cloud-41`)
- **Branch:** `feat/8150-pre-migration-snapshot`
- **Built by:** Sonnet (Dev + fix round). **Designed by:** Opus (BA + Architect).
  **Reviewed by:** Fable, two rounds (data-loss class). **Tested by:** Opus Tester (separate agent).
- **Context:** ADR-0257 decision 1 (Proposed, ut-docs#8168). This change is additive only and
  contradicts no accepted ADR (ADR-0074, ADR-0075 recovery page and Retry, ADR-0100, ADR-0003).

## What shipped

- `internal/db/premigrate_snapshot.go`: before any pending migration on an existing file DB, the
  live boot path (`db.OpenWithOptions(path, db.Options{PreMigrationSnapshot: true})`) takes a
  copy with `VACUUM INTO` to a per-process `.wip-` name. It then blanks delivery notes
  (ADR-0215 D9), reopens the copy read-only, and runs `integrity_check` plus anchor row counts
  against the live DB. It records the sha256, fsyncs, renames, and writes
  `<datadir>/snapshots/index.json` atomically. Any failure → `ErrSnapshotFailed`, no migration,
  live DB untouched.
- **Disk:** free space must be at least 2.5× (db + wal). Otherwise `ErrMigrationDiskLow`
  → recovery page `KindDiskFull` + the existing `disk.low` Problem, deduplicated. Nothing is
  deleted.
- **Cross-process:** an OS lock on `snapshots/.lock` is held over the snapshot and the migration
  loop, and `current` is re-read after taking it.
- **Retention:** ordered by an index `seq`, never wall clock, and never prunes the record just
  taken. It keeps the newest record per distinct `from_version`, up to 3, plus every pinned
  record (`PinSnapshot`/`UnpinSnapshot`, the hook for the quarantine card).
- **Retries:** a Retry with the same from/to and the same anchor counts reuses a re-verified
  copy.
- **Bad index:** an unreadable or wrong-version index is moved aside, and unindexed files are
  adopted as untrusted and pinned `index-lost`. They are never deleted.
- **Seam for T3:** `VerifySnapshot` re-hashes and re-checks and marks a bad record untrusted.
  `LatestTrustedSnapshot` never returns one.
- Plain `db.Open` (backup import, tests, tools) never snapshots.
- **Docs:** `web/help/en/recovery.md` section; ut-docs `architecture/local-backup.md`
  "Pre-migration snapshots" (separate ut-docs PR).

## Findings

Round 1 (Fable): **reject**. Everything below was fixed in the fix round, with a test written
first for each:

| # | Sev | Finding | Status |
|---|---|---|---|
| B1 | blocker | Backwards clock made prune delete the snapshot just taken, then migrate with no copy | fixed (seq order, never prune newest) |
| B2 | blocker | Two processes (provision races the service) deleted each other's wip/final files | fixed (`snapshots/.lock`, per-process tmp names, sweeps never touch final files) |
| M1 | major | Backup import snapshotted the uploaded file (other device's credential) into `backups/snapshots/` | fixed (opt-in, boot path only) |
| M2 | major | Corrupt index → next run deleted old, pinned files | fixed (move aside, adopt untrusted+pinned) |
| M3 | major | `{}`/`null`/future `schema_version` index emptied the folder | fixed (treated as unreadable) |
| M4 | major | Retry/boot loops evicted the only pre-upgrade copy | fixed (reuse + newest per from_version) |
| M5 | major | Snapshots have no age cap and are outside erasure and low-disk housekeeping | **deferred** → epic ut-docs#8149 checklist line |
| m1 | minor | SQLITE_FULL text not classed as disk full | fixed |
| m2 | minor | Duplicate `disk.low` per Retry | fixed |
| m3 | minor | Prune could delete a non-snapshot name from a garbled index | fixed |
| m4 | minor | Doc overclaimed "before anything can write" | fixed (wording) |
| m5 | minor | Nothing pinned the order snapshot → verifyAppliedMigrations | fixed (order test) |
| T1 | minor | sha256 check untested | fixed (byte flip inside a text payload) |
| m6–m8 | minor | Kill only at stage hooks; counts outside tx; no progress for multi-GB copy | accepted / note |

Round 2 (Fable, scoped to the fix): **approve-with-fixes**.
- **N1:** help retention wording → fixed.
- **N2:** stale provision retry comment → fixed (comment states the 5-min-per-attempt worst case).
  Not retrying `ErrMigrationDiskLow` → epic line.
- **N3:** `seq` missing from the doc → fixed.
- **N4** (untrusted/pinned records use retention slots), **N5** (`index-lost` pins never
  expire), **N7** (lock skipped on fresh installs), **N8** (`scripts/promote-super-admin`,
  `scripts/run_migrations` migrate with no copy, pre-existing) → epic ut-docs#8149 checklist lines.
- **N6** (reuse compares counts, not content): accepted. It is narrow, because most edits add an
  `audit_log` row.
- **N9:** nit.

The Tester found that delivery-note blanking in the snapshot has no test (mutation survived). It
is recorded on the epic as a follow-up.

## Verification beyond unit tests

- **TDD re-verified personally by the reviewer:**
  - Swallowing the snapshot error fails 6 tests with `Open err = <nil>`.
  - Removing the copy verification fails the integrity and anchor tests.
  - A no-op lock fails `TestPreMigrationSnapshot_TwoOpenersSerialise` with
    "vacuum into: disk I/O error (5898)".
- **Tester mutation run:** 7 mutations. Every one went red except sha-check (since covered by T1)
  and note-blanking (follow-up).
- **Tester real driven run on the built binary:**
  - A v150 DB booted to v157 left one snapshot. Its sha256 matched the index,
    `integrity_check` = ok, ledger 150, sales intact. Healthz 200.
  - A re-boot took no extra copy. A fresh data dir made no `snapshots/`.
  - A 12 MB tmpfs with 3 MB free → recovery page "not enough free space … nothing was changed".
    The live DB was intact. After freeing space, the snapshot was taken and the till booted.
- **Timing:** `go test ./internal/db/` took 290s on the branch vs 272s on main in a paired run
  (+6.5%).
- **Gate:**
  - gofmt and golangci-lint clean; 30 CI guards rc=0 locally.
  - Full `go test ./...`: every package passed except `internal/pages` and `internal/plugins`.
    Those hit the 10-min local timeout while other test runs shared the 4 cores. They are
    untouched by this diff and are covered by CI.

Pre-flight: help topic `web/help/en/recovery.md` updated; docs-shots n/a (prose-only section, no
screen changed); `reference/`/architecture: ut-docs `architecture/local-backup.md` updated;
`en.json`/meta n/a (no new strings); README n/a (not stale); migration n/a (none added);
follow-ups deferred → epic ut-docs#8149 checklist.

## CI follow-up

`guard-deadcode-baseline.sh` flagged `LatestTrustedSnapshot`, `PinSnapshot`, `UnpinSnapshot` and
`updateRecord` as unreachable: they are seams with no production caller yet. Following the
guard ("land it with its first caller"), they moved to `internal/db/premigrate_snapshot_seams_test.go`.
They return to production code with the migrate-on-copy and quarantine cards. The `pinned_by`
retention rule stays in production and is still exercised by `index-lost` adoption and the pin
tests. The local guard had passed only because its pinned `deadcode` ran under an old local
toolchain; with `GOTOOLCHAIN=go1.27.1` it fails before the move and passes after it.

## Verdict

Approve after round 2's three fixes (applied). Merge when CI is green.
