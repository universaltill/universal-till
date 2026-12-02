# 2026-12-02 — enroll: approval-report reset test raced the goroutine's last frame (ut-docs#7629)

Pre-flight: review record added (here); test-only change (`internal/enroll/approval_report_7153_test.go`), no product code, no user-visible text, no `en.json` key, no help topic, no `reference/` page, README or ADR touched; no follow-up card needed.

## Root cause

`TestResetApprovalReportStopsAnUntrackedReport_7153` read `runtime.Stack` once, right after `resetApprovalReport()` returned, and failed if any `enroll.kickApprovalKeyReport.func` frame was live. In the report goroutine `defer logging.RecoverAndLog` is registered first, so it runs last, after `defer approvalBG.wg.Done()`. The reset's `wg.Wait()` therefore returns while the goroutine is still unwinding that last defer, and a loaded CI runner (run 46594317779, `test-heavy (race - enroll, …)`) can catch the frame. No goroutine can signal its own final frame, so "make reset wait for the real exit" is not possible. The test had to change.

## Fix

- **Deterministic wait check (new).** The test holds `approvalReport`'s mutex, which the goroutine's inflight defer needs before its `wg.Done`, then starts the reset. Once the reset has cancelled the captured `stop` context, `approvalBG.stop` must stay that same context for 200 ms. A reset that waits is blocked in `wg.Wait()`; one that doesn't wait swaps in a fresh context, and the test fails. No live stack is read for this.
- **Immediately after the reset**, the goroutine may only be unwinding. Its stack must not contain `enroll.reportApprovalKeyOnce`, `runtime.selectgo` or `net/http.`.
- **Its exit** gets a 5 s polling deadline instead of a single read.

## Review (Sonnet, independent; author Opus 5.5)

Verdict: approve. Mutants in the reviewer's worktree (`-race -count=10`):

| Mutant | Result |
|---|---|
| no `wg.Wait()` in reset | 10/10 fail |
| no `approvalBG.end()` | hang/timeout (caught) |
| no `defer approvalBG.wg.Done()` | hang/timeout (caught) |
| `Done` before the loop | 10/10 fail |
| benign reorder of `Done` vs the inflight defer | passes (correct) |

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Nit | The 200 ms negative window costs 200 ms per run. | Accepted: the window only weakens on a slow runner and can never fail correct code. |
| R2 | Low | The order of the inflight delete relative to `Done` isn't pinned. | Accepted: harmless, because reset clears the maps afterwards. |

Deadlock and leakage: none. The lock is released on both the pass and fatal paths, and the fatal path drains `done` before `t.Fatal`.

## Verification (personal)

- The old code shows no fail locally, matching the card (0/600 under a busy loop on every core, `-cpu 1,2`). The race is shown by the defer order above.
- New test: `-race -count=50` ok; `go test -race -count=3 ./internal/enroll` ok; `golangci-lint run ./internal/enroll/...` 0 issues; `gofmt` clean.
- Mutant "no `wg.Wait()`": the old single-read check passed it 50/50; the new test fails it 20/20.
