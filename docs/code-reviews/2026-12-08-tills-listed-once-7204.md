# Review: every till is listed once on "Other tills" (ut-docs#7204)

- **Card:** ut-docs#7204 (bug, p1, complexity:easy), lane `lane:cloud-41`.
- **Author:** the routine's session model (test only). **Reviewer:** Sonnet 5.5, independent subagent with no access to the author's transcript.
- `[no-subagent: one-file test-only change; the author wrote the test and the reviewer was a separate subagent on a different model]`

## What shipped

The test `TestTillsOthers_EveryTillIsListedOnce` in `internal/pages/tills_tabs_test.go`. There is no product code change.

#7204's last open item was "Other tills lists tills twice": the merged account table plus an "Enrolled tills" table. The one-tree redesign (ut-docs#7173 and #7097, PR #2790) already removed that.
- The section renders one roster table (`tills_roster.html`), and the Link and Version columns are inside it.
- The merged rows (`tills.Merge`, deduplicated by till id) only drive the banner, the counts, Old entries and the removed-online tags.
- `withoutOldEntries` takes every Old-entry id out of the roster.

Nothing pinned this behaviour, so it could come back unnoticed. The test seeds three tills: a live till that both the account and this network know, a local till unseen for 31 days, and a till only the account knows. It asserts:
- the section renders one `<table`;
- the live till has exactly one roster row and is not in Old entries;
- each old entry is listed once in Old entries and never in the roster.

## Findings

| # | Severity | Finding | Outcome |
|---|---|---|---|
| 1 | Low | A cloud-only device wasn't exercised. | Fixed: added to the test. |
| 2 | Low | Not pinned by this test: a local till unseen for between 24 h and the old-entry threshold, a removed-online till, and a duplicate of the primary row (which has no `data-till-id`). The reviewer read the code and confirmed each case is handled correctly. | Accepted. The removed-online case is covered by `tills_removed_online_7305_test.go`. |
| 3 | Nit | The test comment didn't mention cloud-only devices. | Fixed. |

## Verification

- **Mutation checks.** Each mutation made the test fail, and every product file was restored afterwards.
  - Author: dropping `withoutOldEntries` failed with "must leave the roster".
  - Author: rendering `tills_roster.html` twice failed with "one table, got 2".
  - Reviewer: removing `withoutOldEntries` again made the test fail.
- **Commands run:** `gofmt`, `go vet ./internal/pages/`, `golangci-lint run ./internal/pages/...` (0 issues), `guard-fixed-dates.sh`, `guard-data-access.sh`, and the full `go test ./internal/pages/`.

Pre-flight: test-only change. `web/help` n/a (no behaviour change), `en.json`/meta n/a (no strings), `reference/` n/a, README n/a. Review record: this file.

**Verdict:** approve.
