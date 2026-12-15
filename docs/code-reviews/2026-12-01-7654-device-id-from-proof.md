# Review: record tills.device_id only from proof (ut-docs#7654, epic #7097)

- **Branch**: `feat/7097-proof-device-id` (uncommitted at review time).
- **Change**: the enrol handler records `tills.device_id` only when the
  manager's approval named that device (`RequesterDeviceForToken == body id`);
  a QR/typed token or a mismatching body records nothing. New
  `TillsRepo.BackfillDeviceIDs` fills EMPTY ids from the cloud fleet list
  (first claim wins, never overwrites), called by `accountFleet` after a
  successful fleet read. No migration.
- **Reviewer**: combined independent Reviewer of batch f (Opus 5.5).

## Checks

- `RequesterDeviceForToken` is a read (approved + unexpired row), now hoisted
  above the rename rule and run once per enrolment; the error path is the same
  localized 500 as before.
- The replace branch (`ReplaceEnrolmentDevice`, manager-approved) is unchanged.
- Backfill SQL: `COALESCE(device_id,'') = ''` and `NOT EXISTS` another row
  with that id, in one statement: no overwrite, no duplicate holder.
- TDD: Tester reverted `sync_api.go` and saw
  `TestSyncEnroll_DeviceIDNotRecordedFromSelfAssertedBody` fail ("a
  self-asserted device id was recorded"). Re-ran here:
  `go test ./internal/data -run Backfill` and
  `./internal/pages -run 'TestSyncEnroll_(DeviceID|Approved|Rename)'` pass.
- Tester's full run: only the two vendored-schema env failures (stale sibling
  ut-docs) and one load flake that passes alone.

## Findings

| # | Sev | Finding | Triage |
|---|-----|---------|--------|
| 1 | Medium | The fleet entry's `till_id` is **reported by the till itself** (`discovery.ReportedTillID`, `enroll.go:1523`); only its `device_id` is cloud-authenticated. A device can therefore bind ITS OWN device id to any till row that still has an empty id (e.g. a powered-off pre-118 sibling that never reported a till id), squatting that row: the real sibling's backfill then never lands, and `TillByDeviceID(<attacker id>)` resolves to the sibling's row. It cannot record a sibling's device id (the card's attack is closed). Whether a squatted row matters depends on what the recover forward (PR #2854, not on main) vouches from the local row (role/name). | Not blocking this card (acceptance met; feature dark). Follow-up for Dev/Architect before #2854 merges: drop till ids claimed by more than one fleet device (today `m[TillID]` is last-wins), and have the recover forward vouch from the cloud's record, not the local row's attributes. |
| 2 | Low | Backfill runs on every till that reads the fleet, replicas included; a replica's `tills` table is bundle-synced from main. | Follow-up: guard to the main till (Dev noted the same). |
| 3 | Low | No page-level test of `backfillDeviceIDsFromFleet` (repo-level only). | Accepted with finding 1's follow-up (add the ambiguity test there). |
| 4 | nit | The epic note (acceptance box 4: keep `till_self_heal_stores` to post-118 shops until this ships) stays an operational item for the orchestrator. | Orchestrator. |

Pre-flight: no user-visible change (help n/a), no en.json keys, no migration;
review record added; follow-ups 1-2 to be filed as one Backlog card on epic #7097.

## Verdict

**APPROVE** (non-blocking findings 1-3 go to a follow-up card on epic #7097).
