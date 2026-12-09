# Code review: till.log names the running build before a boot can fail (ut-docs#7911)

Date: 2026-12-09 · Branch: `fix/7911-boot-version-log` · Lane: `lane:cloud-41`
Author: Sonnet (Dev subagent) · Reviewer: Opus (independent subagent) · Tester: Opus (separate subagent)

## Context

ut-docs#7911: on a Windows VM, a till booted into recovery mode with the old
"migration 115 … renumbered, delete the data" message. Only a v0.36.3-or-older
binary can print that message on data a newer binary had already migrated.

- The card's title ask was a clear "this data is newer than this app" message.
  That shipped with ut-docs#6958 (`ErrDatabaseNewerThanApp`, recovery
  `app_older_than_data`, first release v0.36.4). The VM had reinstalled
  v0.36.3, which predates it.
- The open question is how a 0.36.3 → 0.37.1 self-update ended with an old
  binary on new data. It can't be settled from code (BA notes: second install
  sharing the data dir, timeline mix-up, or NSIS skipping a locked file). It
  also couldn't be settled from the log, because till.log named the version
  only after the database opened.

This change makes the next occurrence diagnosable. The cause and the hardening
are tracked on ut-docs#8028, the uninstaller on ut-docs#8029.

## Change

- `internal/app/app.go`: right after the log file attaches, before the
  data-dir lock and the DB open, `Run` logs
  `unitill-pos starting: version=… exe=… data_dir=…` (`bootIdentityLine`).
  A data-dir lock refusal, or any other lock error, is now logged to till.log
  before `Run` returns. Before this, it reached only stderr, because main's
  `Fatalf` runs after the file detaches. This matters for the "stale second
  copy" candidate.
- `internal/recovery/serve.go`: the "boot failed … serving recovery screen"
  line carries `(version=…)` (`bootFailedLine`).
- `web/help/en/recovery.md`: one sentence. When the till shows this screen,
  the first log line for that start names the version, program path and data
  folder.

## Review findings (Opus) and outcome

| # | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | Medium | The help sentence said the line is written "even when the till cannot start". That isn't true when config fails to load or file logging is off. | Fixed: the sentence is scoped to "when the till shows this screen". |
| M2 | Medium | A lock refusal or other hard error after attach reached only stderr, so till.log showed "starting" with no reason. A stale second copy would append `version=OLD` silently. | Fixed: the lock refusal and other lock errors are logged before return. Other post-attach returns are unchanged. Deferred: a catch-all deferred logger was judged larger than this slice. |
| L1 | Low | No test pinned where `Run` writes the line (also raised by the Tester). | Fixed: `TestRun_LogsIdentityBeforeRecovery` reads till.log from the `recoveryServe` stub. `TestRun_LogsDataDirLockRefusal` holds the lock and asserts the identity line and the refusal. |
| L2 | Low | The version assertion is a substring check. | Accepted: the exact format is pinned by `TestBootIdentityLine`. |
| L3 | Low | The help sentence left out the data folder. | Fixed with M1. |
| L4 | Low | There are now two "starting" lines. The old one only reaches stdout, because it runs before the file attaches. | Accepted. |
| L5 | Low | The `os.Executable` error is dropped. | Accepted: the line prints `exe=unknown`. |

Usernames in paths: the exe path may contain the Windows user name. The data
dir, which `TillStartupInfo` already logs, contains it too, so nothing new is
exposed.

## Verification

- Tester driven run: a real binary built with `Version=9.9.9`, on a DB whose
  ledger was set to 999 (embedded max 145). It booted into recovery, and
  till.log showed the identity line (line 14) before
  `boot failed (app_older_than_data) … (version=9.9.9)` (line 15).
- Mutations (orchestrator, run in a throwaway copy):
  - Removing the identity `log.Infof` fails both new `Run` tests.
  - Moving it after the lock fails `TestRun_LogsDataDirLockRefusal`.
- Tester mutations on the helpers: dropping the version, dropping the exe, or
  changing `(version=` are each caught.
- Gate: `gofmt -l .` empty; `go build ./...`; `go vet`; `go test` for
  `internal/app`, `internal/recovery`, `internal/db` and `internal/logging`;
  `golangci-lint` 0 issues; CI `build`-job guards. The failures seen locally are
  pre-existing on `main` or environmental, and none is in a touched file:
  - `guard-core-neutral` (cryptovision files) and `guard-android-i18n`
    (`reader_start_failed` meta) fail on `main` too.
  - `guard-armv7-seccomp` needs qemu.
  - `guard-deadcode-baseline`: the local tool was built with go1.26.
  - `guard-cloud-mirror-link` needs PR arguments.

Pre-flight: help topic → updated (`web/help/en/recovery.md`); `en.json` keys → n/a (log text only); reference/contract → n/a; README → n/a; mirrors → n/a (no file on `cloud-mirror-files.txt`); follow-ups → ut-docs#8028 (root cause, updater/NSIS hardening, pending-marker Problem, Store build), ut-docs#8029 (Windows uninstaller keeps data, help section).
