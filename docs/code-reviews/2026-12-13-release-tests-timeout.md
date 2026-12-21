# Review: release-tests per-package timeout (2026-12-13)

Scope: `.github/workflows/release.yml` job `release-tests`,
`scripts/ci/release-job-timeouts_test.sh`.

Problem: the `Release` workflow failed three times on 2026-12-13 (runs
49090217672 cancelled at the 45 min job limit; 49094814440 and 49099169863
`panic: test timed out after 20m0s` in `internal/plugins`, no assertion
failing). ci.yml's `test-heavy (internal/plugins)` leg takes 13-19 min on
recent runs, so the `-timeout 20m` set in release.yml (01aa4c18c, for
internal/pages; plugins split in 77725a61f, ut-docs#643) has no margin.

Change: `internal/plugins` gets `-timeout 30m` in its own `go test` command
(it already was one); the bulk command stays at 20m. Job
`timeout-minutes` 45 -> 55 = 20 + 30 + 5, so each command's own deadline
(and its goroutine dump) still fires before GitHub kills the job: the
ut-docs#2274 intent (a hung test fails loudly) is kept. The pinned test now
requires 30m for the plugins command and `timeout-minutes >= sum of
-timeouts + 5`. Its two GNU-only `sed` calls were made portable (BSD sed).

Note: ci.yml's plugins leg is also `-timeout 20m` (job 40m), not longer;
it is left unchanged here and shares the same thin margin.

Checks: `release-job-timeouts_test.sh` (incl. self-tests), actionlint on
release.yml (only pre-existing SC2046 warnings), other release-*_test.sh and
ci-heavy-tests_test.sh pass. Full Go suite not run (workflow-only change).
