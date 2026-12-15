# enroll: rejoin log test races the background approval-key report (follow-up of ut-docs#7403 merge)

`ci` on `main` at `a9be9a94` (run 48034141681, job 147375668781) went red in
`test-heavy (race - enroll, …)`. The failing test was
`TestPairRejoinNeverLogsTheCodeOrToken`, with a DATA RACE.
- **Writer:** the goroutine started by `kickApprovalKeyReport`
  (`approval_report.go:266`). `PairRejoin` starts it and does not wait for
  it. Its `Debugf` reaches `logging.teeCapture`.
- **Reader:** the test's `logged.String()` (`rejoin_owner_test.go:191`).
- **Cause:** the capture writer was a plain `strings.Builder`.
  `CaptureForTest`'s contract says "w must be safe for concurrent use".

This failure is not caused by the #7403 change, which is in `internal/data`
only. It is intermittent: `ci` on the base `dca857c8` was green, and 4 full
`-race` runs of the package here passed before the fix.

## Change
- `internal/enroll/rejoin_owner_test.go`: the test uses the package's
  existing `captureLog(t)` (`rotate_test.go`), a mutex-guarded buffer, and
  drops the now-unused `logging` import. This is test-only.

## Review
[no-subagent: one-file, three-line test-only change that swaps in the
package's existing locked capture helper; no production code touched.]
- The race is covered: every read and write of the buffer now goes through
  `syncBuffer`'s mutex. `t.Cleanup` restores the capture, as `defer` did
  before.
- Not covered here: ~24 other `CaptureForTest(&…)` sites in other packages.
  Those that pass a plain builder carry the same latent risk if their code
  under test logs from a goroutine. They are left as they are, since none
  has failed.

## Verification
- `go vet ./internal/enroll`, gofmt clean; `go test -race -count=3
  ./internal/enroll` ok.

Pre-flight: help n/a; docs-shots n/a; en.json/meta n/a; reference/README n/a
(test-only).
