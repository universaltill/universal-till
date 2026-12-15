# 2026-12-03 — three race-flaky tests made deterministic (ut-docs#7673)

Pre-flight: till user-visible behaviour: n/a (test-only, plus a test seam var `recoveryServe` and one production line that reads the bus's existing clock seam); help/docs-shots: n/a; `reference/`: n/a; `en.json`: none; README: n/a; ADR: n/a; migration: none; signing/manifest mirrors: n/a; review record: here; follow-ups: #7682 (pre-existing, cold compile overruns setup's 5 s budget in production).

## What shipped

Branch `fix/7673-race-flaky-tests` (Sonnet build, 2026-12-01; review fixes 2026-12-03).

1. **`internal/plugins` `TestEventBus_Publish_ChannelFullDiagnosticThrottled`.** `shouldWarnChannelFull` (`ipc.go`) read `time.Now()` instead of the bus's `eb.clock()` seam (nil `now` → `time.Now`, so production is unchanged). Tests drive a `fakeClock`; a new check at window − 1 ns pins the boundary. The burst no longer crosses a real 1 s window on a slow runner.
2. **`internal/app` `TestRun_DemoOnWithoutMarkerRefusesToStart`.** `runGateCase` waits on an event (Run returns, or a stub signals that `pages.Init` / recovery mode was reached) instead of a 30 s timer; new `recoveryServe` seam in `app.go` (same idiom as `pagesInit`). The test uses `seedMigratedDB`.
3. **`internal/pages` setup tax tests.** Whichever test first compiled the tax guest paid a cold wasm compile (~15 s under `-race`) inside setup's timed 5 s install attempt. Tests whose timed request loads the guest warm the shared compile cache first (`publishGBTaxWarm` → `DryAskWasm`, at most 2 attempts, writes nothing). The 5 s budget is unchanged.

## Review (Opus 5.5, independent; author Sonnet)

Verdict: **APPROVE WITH FIXES** (no high/medium). **Final: APPROVED** — R1, R3, R4 fixed on the branch; R2 accepted.

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Low | `demo_gate_test.go`: on the broken-gate path the test called Fatal right after `cancel()` without waiting for Run, so `t.TempDir` cleanup raced the still-running Run ("directory not empty" noise). | Fixed: wait on `done` (30 s safety bound) before Fatal. |
| R2 | Low | Pre-existing: the gate assertion matches `"marker"` anywhere in Run's error. No current boot cause contains it. | Accepted (pre-existing, theoretical). |
| R3 | Nit | Comment overstated `seedMigratedDB` (template built once per binary; first caller still pays). | Fixed: comment says the event wait is what removes the flake. |
| R4 | Nit | `TwoEligibleTaxListingsInstallNothing` and `TestWizardTaxStepFollowsTheCatalog` warmed a guest they never load. | Fixed: back to `publishGBTax`. |

Checked and found sound: `eb.clock()` takes no lock (safe under `dropWarnMu`); `served` is buffered 2, each stub sends once; no `t.Parallel` in `internal/app`, so swapping the package vars is safe; DryAskWasm uses a private unregistered runtime and writes nothing; two failed warm-ups Fatal and the timed request still asserts the install, so the warm-up cannot hide a regression; no SQL added; `guard-data-access.sh`, `guard-fixed-dates.sh` exit 0 (`time.Unix(1_700_000_000)` is 2023).

## Verification

- Reviewer: `go build ./...`, `go vet` (3 pkgs), `gofmt -l` clean; plugins `-race -count=20` 40/40; app `TestRun_Demo` `-race -count=5` 30/30 (0.5–0.7 s each after the one-time template build); pages setup/App Store tax tests `-race -count=2` 14/14.
- TDD re-verified by the reviewer: `ipc.go` back to `time.Now()` → both throttle tests fail ("call after the throttle window elapsed should warn again", "expected a second 'dropped' audit row… got 1"); restored → pass. `enforceDemoGate` returning nil → `pages.Init reached — the demo gate must refuse before serving`; restored → pass.
- After the review fixes (orchestrator): app `TestRun_Demo` `-race -count=3` ok; pages setup/App Store tax tests `-race` ok; `golangci-lint` on the 3 packages 0 issues.
- Earlier (Tester, 2026-12-01): 20/20 under `-race` with load for each of the three; without the warm-up the pages failure reproduced every time.
- Full `internal/pages` under `-race`: CI (does not finish locally in reasonable time).
