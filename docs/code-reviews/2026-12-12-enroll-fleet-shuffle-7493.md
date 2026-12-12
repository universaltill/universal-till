# Review: enroll fleet tests no longer fail by test order (ut-docs#7493)

- **Date:** 2026-12-12
- **Card:** universaltill/ut-docs#7493
- **Branch:** `fix/7493-enroll-fleet-shuffle`
- **Roles:** Dev (orchestrator, Opus; one test file, `[no-subagent: test-only, one file, no product change]`), Tester + Reviewer (separate Sonnet agent in a detached worktree, independent of the author)
- **Pre-flight:** test-only change; help topic n/a (no behaviour change); en.json / en.meta.json n/a; `reference/` n/a; README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`); docs-shots n/a; kiosk n/a.

## Cause
`enroll.Effective(cfg)` lets the package's live identity override the caller's config: with `identityReplaced` set and no env pin, `StoreID` and the bearer come from `cur` (via `liveToken`), even when `cur` is empty. An earlier test that replaced the identity left that state behind, so the fleet tests' config lost its store and token, `CredentialsComplete` failed, and `FleetWithRemoved`/`Fleet` returned "till is not registered". Reproduced on `main` (`c04a0e12`) with `go test -race -count=2 -shuffle=1796086344449136688 ./internal/enroll/` (`TestFleetWithRemovedNewCloud`).

## What shipped
`internal/enroll/fleet_removed_test.go`: `fleetTestCfg(t, url)` calls `resetState()` before building the config and registers `t.Cleanup(resetState)`, so all five fleet tests own their identity state. No product code changed; no test skipped.

## Verification
- Revert → fail, restore → pass (author, and separately the Reviewer): with the test change reverted the seed above fails with "till is not registered" in both iterations; restored, it passes.
- `go test -race -count=3 -shuffle=on ./internal/enroll/`: 6 runs (author) + 5 runs (Reviewer), all `ok`.
- `gofmt -l internal/enroll` clean; `go vet ./internal/enroll/`, `go build ./...` ok; `scripts/ci/guard-fixed-dates.sh` green (the file's only dates are 2026-11-25, outside the window).

## Findings (Reviewer)
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | nit | `fleetTestCfg` both resets state and builds the config | Accepted: the doc comment says so |
| 2 | nit | Any new test calling `Effective`/`Fleet` without `resetState` can hit the same leak | Accepted: Go has no per-test hook; 11 shuffled runs found no other order-dependent test |
| 3 | note | WIP commit subject | Fixed: squashed before the PR |

`resetState` covers every input `Effective` reads (`cur`, the `*Explicit` flags, `identityReplaced`, `vouchedDevice`); no test in the package uses `t.Parallel`, so the cleanup cannot race another test.

**Verdict:** ship.
