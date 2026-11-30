# Review: internal/app tests start from a migrated DB (ut-docs#7275, remainder)

- **Change**: test-only, 8 files in `internal/app/*_test.go`. They now use the
  existing `seedMigratedDB` (universal-till#2807) wherever migrating a brand-new
  DB is not what the test is about.
- **Author**: Sonnet 5.5 (Dev subagent). **Tester + Reviewer**: Opus 5.5, one
  independent pass (complexity:easy).
- **Pre-flight**: test-only, so help, docs-shots, reference, README, en.json and
  ADR are all n/a (no behaviour change). Review record: this file. Follow-ups: none.

## What shipped

| File | Tests now seeded |
|---|---|
| `demo_gate_test.go` | `DemoOffOnFlaggedDatabaseRefusesToStart`, `DemoWithAuthOffRefusesToStart`, `DemoBootFailureExitsInsteadOfRecoveryMode` |
| `demo_network_test.go` | `DemoModeStartsNoNetworkService`, `DemoOffStartsEveryNetworkService` |
| `printer_charset_boot_test.go` | `AdoptsPrinterCharsetDefaultOnBoot` |
| `recovery_mode_test.go` | `BootFailureServesRecoveryModeThenRecoversOnRetry` (still corrupts a real migrated file) |
| `restore_numbers_boot_test.go` | `TestJumpNumbersAfterRestore_*` (2) |
| `restore_numbers_copied_host_6907_test.go` | `openFolder` seeds only when no DB file exists yet, so a copied folder keeps A's DB |
| `restore_numbers_detected_6294_test.go` | `newRestoredBoot` (all `TestBoot_*`) |
| `provision_test.go` | `TestOpenWithRetry_SucceedsFirstTryAgainstAnAlreadyMigratedDatabase` |

Left as-is, with the reason: `TestRun_DemoOnWithoutMarkerRefusesToStart` (the only
Run boot on an empty data dir, so it still migrates a fresh DB). Tests that
already use `testsupport.MigratedDBFile`, and tests that only read `Run`'s source
or open no new DB, were not touched.

## Findings (Opus 5.5)

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| F1 | L | `provision_test.go` doc comment | Said the service's migration is "simulated by a first db.Open"; the seed now does that. | fixed (comment) |
| F2 | L | `recovery_mode_test.go` | The `seed` db.Open/Close after `seedMigratedDB` is now redundant. It is harmless as a sanity reopen. | accepted |
| F3 | info | package | Fresh-DB migration coverage that remains: `DemoOnWithoutMarkerRefusesToStart` (Run creates and migrates a fresh DB before the demo gate), e2e `run-till-*.sh` (each till on a `mktemp -d`), and `internal/db` (`TestMigrations_FreshInstallSkipsNothing`, `TestOpen_CreatesAndMigratesMissingFileInExistingDir`). Not a gap. | accepted |
| F4 | info | migration 091 | `stock_upload_state.stream_id` is minted at migration time, so it is now identical across seeded DBs. Nothing in `internal/app` reads it. | accepted (note for future tests) |

Checked and fine: no test mutates the shared template bytes; there is no
`t.Parallel` in the package; `sync.Once` plus the cached error is race-clean;
the template is closed (WAL folded) before it is read; `seedMigratedDB` creates
the directory with `MkdirAll` and uses no cwd-relative path.

## Tester verification

- Baseline on `origin/main` (`add1b4b7`), `go test -race -count=1 -v ./internal/app/`:
  10m14s wall time, 22 tests at about 22-25 s each.
- After: `go test -race -count=1 ./internal/app/` ok, 95.9 s test time (2m15s wall
  including the race build). Per test: demo/printer/recovery 0.3-2.0 s,
  `TestBoot_*` 0.26-0.70 s.
- `go test -count=2 -run 'TestBoot_|TestJumpNumbers|TestRun_Demo|TestRun_Boot'`
  ok; `-shuffle=on` ok (no order dependence).
- `gofmt -l`, `go vet`, `golangci-lint run ./internal/app/...` (0 issues) and
  `guard-fixed-dates.sh` all clean.
- **The seeded tests can still fail.** Mutation checks:
  - Disabling `checkHostMove` in `internal/enroll/restored.go` failed three 6907 tests.
  - Forcing the unrecoverable path in `app.go` failed the recovery-mode test.
  - Both mutations were restored afterwards.
- No driven run: there is no runtime or UI change.

## Verdict

**Ship.**
