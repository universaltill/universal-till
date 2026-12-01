# Review: new-shop approval-key report carries the new device id (ut-docs#6424, L4 review L5)

- **Change**: `internal/enroll/reregister_5145_test.go` only (test-only). Item
  "L4 follow-up (review L5)" of ut-docs#6424.
- **Author**: Opus 5.5 (orchestrator; one-file test change, `[no-subagent: one
  test file, no production code]`). **Reviewer**: Sonnet 5.5, independent
  fresh-context subagent, one round. **Tester**: Sonnet 5.5, separate subagent.
- **Pre-flight**: no user-visible behaviour, no `en.json` key, no help topic,
  no `reference/` page, no ADR, no README change (test-only). Review record →
  this file.

## What shipped

| Item | Change |
|---|---|
| `newScriptedCloud` | Records `POST /api/v1/stores/devices/approval-key` (bearer + body) and answers 404, the same final "ignored" outcome the default mux gave before, so existing tests are unchanged. |
| `TestStartAsNewStoreReportsTheApprovalKeyUnderTheNewDeviceID` | After a new-shop 2xx, waits for the background report under `Bearer tok-fresh`; every such report carries `store_id` `store-abc` and a proof of possession that verifies over the candidate device id and **not** over the old `till-dev-1`. |

## Findings (Sonnet 5.5, 2026-12-01)

| # | Sev | Where | Finding | Status |
|---|---|---|---|---|
| L1 | L | test, `len(fresh) != 1` | Init's report goroutine for the old identity re-resolves the live identity per attempt; a late attempt after the adopt would also go out under `tok-fresh` → "2, want 1" flake under load. | fixed: no count; every report under the new credential is verified |
| L2 | L | test, poll loop | Breaks at the first report, so "== 1" could not see a later duplicate; the assertion overstated. | fixed with L1 |
| N1 | nit | cleanup order | `t.Cleanup(resetApprovalReport; resetState)` runs after the server closes and Init's own wait; correct. | no change |
| N2 | nit | ut-docs#6644 shape | `approvalkey.Shared()` writes under TestMain's process-wide dir, not a per-test TempDir, and `resetApprovalReport` waits on `approvalBG.wg`. Not a risk. | no change |

No High or Medium findings.

## Verification

- Mutation: `internal/enroll/pair.go` `cur.DeviceID = newID` removed → the test
  fails ("no approval-key report under the new credential"); restored.
- `go test -race -count=20 -run TestStartAsNewStoreReportsTheApprovalKeyUnderTheNewDeviceID ./internal/enroll/` ok after the fix.
- Tester results: see the ut-docs#6424 close-out comment.
