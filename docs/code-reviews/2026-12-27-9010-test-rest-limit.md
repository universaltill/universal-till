# Review record: test-rest gets the 20-minute test limit (ut-docs#9010)

**Problem.** `test-rest` ran with Go's default limit of 10 minutes per package.
`internal/db` took 414 to 586 s there and then went over 600 s on main (run
52062366346). It was slow, not stuck: the test running at that moment had run
for one second.

**Change.** `go test -timeout 20m` in `test-rest`, as `release-tests` in
`release.yml` already has. The job's `timeout-minutes` goes from 30 to 35 (20,
plus the default 10 of the second command, plus 5), so that Go's limit fires
first. `scripts/ci/ci-heavy-tests_test.sh` checks both; both checks failed
before the change. Its search for the excluded packages accepts the new flag.

**Not changed.** No test, no till code. Why `internal/db` takes so long is
ut-docs#7168.
