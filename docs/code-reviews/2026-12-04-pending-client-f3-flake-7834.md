# Review: flaky TestPendingClient_F3 (ut-docs#7834)

Date: 2026-12-04 · Lane: lane:cloud-41 · Author: Opus 5.5 · Reviewer: Sonnet 5.5 (independent) · Tester: Sonnet 5.5

## What shipped
Test-only, `internal/fleetlink/pending_client_test.go`. No production code changed.

- **Root cause.** Under CPU load the hub link's 150 ms write timeout (`fastConfig`) can drop the link. The client
  (`WatchPending`) treats that as retryable and redials. A new link learns an earlier `Resolve` only through
  `ServeConn`'s `recheck`. Production passes a store-backed recheck (`internal/pages/sync_link.go`); the test env
  passed `nil`, so the redialled link never heard the status and `gotResult` timed out at 8 s. A failure probe
  showed `dials 2, links 1`. This is a gap in the test harness, not a product bug.
- **Fix 1 (the hang).** `pendingEnv` gets a `resolved` slot, a `recheck()` passed to `hub.Serve`, and a `resolve(st)`
  helper that stores the status and then resolves the live link. F1, F3 and F5 resolve through it.
- **Fix 2 (F3's dials check).** F3 uses a 2 s `WriteTimeout` on both sides. F3 asserts that only the client's 80 ms HTTP
  Timeout cannot cut the link (`dials == 1` after 400 ms). A 150 ms write-timeout drop on a loaded runner would
  fail that check for an unrelated reason.

## Verification
- **Red before** (12 busy loops on 4 cores): `go test -race -count=30 -run TestPendingClient_F3` FAILED 3/30, and the
  Tester's run failed again with "WatchPending did not return".
- **Green after, under the same load:** `-count=40` passed (orchestrator), `-count=20` passed (Tester, the card's
  acceptance), and `-race -count=5 -run TestPendingClient` passed.
- **Tester mutations under load, `-count=30`:**
  - keeping the recheck and reverting F3's timeout passed;
  - keeping the 2 s timeout and passing a `nil` recheck FAILED.
  The recheck carries the hang fix.
- **Full package:** `go test -race ./internal/fleetlink/` passed, and `gofmt` and `go vet` are clean.
- No UI or runtime surface changed, so no driven app run was needed.

## Findings
1. LOW: the 2 s timeout is a second fix, separate from the recheck. Accepted and recorded above as Fix 2.
2. LOW: every env-backed test now has the recheck path. F1 and F5 still wait for `hub.Len() == 1` before
   resolving, so they still drive the live frame. F6 and F8 never resolve. No test is weakened. Accepted.
3. NIT: name the line in `sync_link.go`. Not done, because line numbers in comments go stale.

Verdict: approve.

Pre-flight: help/docs-shots n/a (test only); reference n/a; en.json n/a; README n/a; follow-ups none.
