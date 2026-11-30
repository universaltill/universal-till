# Review: plugin uninstall race recreates an empty plugin-data/<id>/ (ut-docs#7239)

- **Change**: `internal/db/plugindb/manager.go`, `upgrade.go`, tests
  (`uninstall_race_7239_test.go`, one fixture in `plugindb_test.go`);
  ut-docs `reference/plugin-host-functions.md` (one line, docs-first PR).
- **Author**: Opus 5.5 orchestrator (`[no-subagent: one-file fix in
  manager.go plus its one-line hook in upgrade.go]`). **Tester**: separate
  Opus 5.5 subagent. **Reviewer**: Sonnet 5.5 subagent (a different model
  from the author), one round.
- **Pre-flight**: help topic → n/a (no till UI or operator behaviour);
  `make docs-shots` → n/a; en.json → no key; `reference/` → updated
  (`plugin-host-functions.md`, db_* uninstall line); README → n/a; RTL →
  n/a; mirrors → n/a (no ABI, manifest or host-function signature change).

## Cause

`UninstallRetained` closes the store and renames `plugin-data/<id>` to
`.removed/<id>-<date>` under the id lock. A `db_exec`/`db_query` from the
still-loaded instance (or `dbEvent.finish`'s checkpoint) waiting on that lock
then went through `Open`'s slow path, and `safeDir(id, true)` created a new,
empty `plugin-data/<id>/` with a fresh database. The next reinstall's
`Restore` returned `ErrExists`, which `restoreRemovedDataForInstall`
swallows, so the kept data silently stayed in `.removed`.

## Fix

`Manager.gone` (in memory, guarded by `mu`, written under the id lock):
`UninstallRetained` marks the id after the move (and when there was no
data); `Open`'s slow path returns `ErrUninstalled` for a marked id;
`Restore` and `MigrateForInstall` (the install steps) clear it. A guest sees
`-3` (`hostErrInternal`, the default mapping). The mark resets on restart,
when no uninstalled plugin is loaded.

## Findings (reviewer)

- Should-fix — `Restore` cleared the mark before it succeeded: a failed
  Restore on the failed-uninstall undo path would let the still-running
  plugin recreate the empty dir. **Fixed**: cleared only on nil,
  `ErrNotRemoved` or `ErrExists`; test `TestFailedRestoreKeepsTheRefusal`
  (fails on the first version, passes now).
- Should-fix — when `UninstallPlugin` fails after the data moved, the
  plugin's db calls get `-3` until the undo's `Restore` runs. **Accepted**:
  the window is the length of one failed DB transaction, and before this
  change the same calls created an empty database (the bug).
- Nit — docs wording "until a reinstall puts the kept data back" →
  "until the plugin is installed again". **Fixed**.
- Nits accepted: the concurrent test is probabilistic (the deterministic
  test covers the invariant); no integration test through
  `UninstallPluginTree`; `gone` keeps one tiny entry per uninstalled id
  until restart.

## Verification

- Tester: the 3 new tests fail on the pre-fix code (3/3 runs, the
  concurrent one on round 0) and pass with it; `go test -race -count=3
  ./internal/db/plugindb/` and the concurrent test `-race -count=20` pass;
  no legitimate path refused (fresh reinstall incl. plugins without a db
  block, failed-uninstall undo, upgrade, rollback).
- `internal/plugins`: CI `test-heavy (internal/plugins)` green on
  `9317d113` (the local run hit the 10-minute default test timeout on this
  4-CPU box, no assertion failure). `go vet`, gofmt, `golangci-lint` on the
  package (0 issues), guards data-access, fixed-dates, core-neutral,
  mail-addresses, ci-tests-sandboxed.
