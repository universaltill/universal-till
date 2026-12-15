# Code review: customer-visits test reads the clock twice (ut-docs#8071)

- Date: 2026-12-10
- Card: ut-docs#8071 (test-only, universal-till)
- Author: orchestrator inline, one-file fix (Opus 5.5) `[no-subagent: one-line test fix in one file]`
- Tester: separate subagent (Opus 5.5)
- Reviewer: Sonnet 5.5 (independent, different from the Opus author)

## What shipped

`internal/data/customer_page_repo_test.go`,
`TestCustomerVisits_IncludesReturnsLinkedToCustomersSales`: the archived
original sale was inserted at `cpAt(20)`, and the last-visit check then
compared `LastVisit` with a second `cpAt(20)` call. `cpAt` formats the wall
clock to the second, so when a second boundary fell between the two reads
(likely under a slow full `-race` run) the test failed. The test now reads
`origArchAt := cpAt(20)` once and uses it for the insert and the
expectation. No production code changed; the test is not skipped.

## Verification

- Red/green, done by the author, the Tester and the Reviewer each in their own
  checkout. With a temporary `time.Sleep(1100ms)` before the last-visit
  block, the old file fails at `customer_page_repo_test.go:341: last visit = [{ID:c1 … LastVisit:2026-11-20T02:46:43Z}]`
  and the fixed file passes. The sleep was not committed.
- Stress: `go test -race -count=20 -run 'TestCustomerVisits_IncludesReturnsLinkedToCustomersSales$' ./internal/data/`
  passed while a parallel `go test -race ./internal/data/` loaded the CPU.
- Package gate: `gofmt -l internal/data` (clean), `go vet ./internal/data/`,
  `go test -race ./internal/data/...` (pass, 824 s with `-timeout 30m`; CI keeps
  `internal/data` out of its `-race` leg), `guard-fixed-dates.sh`, `guard-data-access.sh`. All pass.

## Findings

| # | Severity | Finding | Outcome |
|---|----------|---------|---------|
| 1 | Info | The rest of the file was checked for the same re-read pattern. `TestListCustomersPage_PaginatesAndLastVisitSpansArchive` already reads `cpAt(10), cpAt(2)` once and compares those variables. Other `cpAt` calls only set order, with offsets whole days apart, or are never compared, such as the `INSERT OR IGNORE` reset batch at `cpAt(90)`. | Accepted: no other instance. |
| 2 | Info | Every timestamp is "now minus N days", so a UTC date change during the run shifts the dates. No assertion compares a calendar date, so this cannot fail a test. | Accepted. |

Verdict: **approve** (Reviewer: no findings at any severity).

Pre-flight: help topic n/a (test-only); reference n/a; README n/a; en.json/en.meta.json n/a (no keys); mirrors/ADR n/a; review record: this file. Deferred: none.
