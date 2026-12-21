# Review — last restart in the bug-report bundle (ut-docs#8118)

Branch `feat/8118-restart-in-bug-report`; companion ut-docs branch
`docs/8118-restart-in-bug-report` (`reference/contracts/issue-report-v1.md`,
`reference/app-data-inventory.md`).

Author: Sonnet (Dev). Reviewer: Opus 5.5 (independent, different model).

## What shipped

- `internal/data/till_restart_repo.go`: `POSRepo.LastTillRestartSince` reads the
  newest `settings`/`till_restart` audit row at or after `since`; selects only
  `created_at` and `data_json`, never `actor_id`.
- `internal/issuereport`: `Restart{At, Mechanism, Platform}` and
  `Meta.LastRestart` (`last_restart`, omitted when none); `LastRestartLookup`
  hook called at save with a 24 h window, re-checked in Go; mechanism and
  platform mapped onto closed sets (`reexec|in_process|other`, GOOS set |
  `other`); a lookup error only warns, the save goes on.
- `internal/cloudsync`: the restart rides as one extra `logs` line
  (`<RFC3339>\trestart\tmechanism=… platform=…`, redacted, re-sanitised from
  the local meta.json), merged by time. No new multipart field, no cloud change.
- `internal/pages/init.go`: wires the hook (2 s timeout off `bgCtx`).
- `web/help/en/bug-reporting.md`: one sentence (time and how, never who).

## Checks made

- **Privacy:** approver never selected; `Restart` has no actor field; only the
  `Line()` string is uploaded (meta.json is not sent wholesale).
- **Log-line injection:** both strings are exact-match closed sets, re-applied
  in `Line()`; time is formatted by Go. A tampered meta.json yields `other`.
- **Time parsing:** the only writer (`till_restart.go`) stores
  `time.Now().UTC().Format(time.RFC3339)`; repo compares via `datetime()` and
  parses RFC3339; a row that does not parse is treated as none (no error).
  The query matches `idx_audit_log_entity_action_created_dt`
  (`entity_type, action, datetime(created_at)`), so no table scan.
- **24 h window:** computed once (`restartNow` seam), passed to the repo and
  re-checked (`!r.At.Before(since)`); tests pin both.
- **Failure paths:** nil hook, not-found and error all leave `last_restart`
  out and the save succeeds (tests).
- **Android in-process restart:** `pages.Init` runs again on the in-process
  restart and reassigns the hook with the new `db`/`bgCtx`; between drain and
  re-Init no report can be saved, and a call on a cancelled ctx only warns.
- **Raw SQL only in `internal/data`:** `guard-data-access.sh` green.
- **Fixed dates:** all test times derive from `time.Now()`;
  `guard-fixed-dates.sh` green.

## Findings

| # | Severity | Finding | Resolution |
|---|---|---|---|
| 1 | Medium | `TestIssueReportPost_CarriesLastRestartFromDB` claimed to prove the approver never leaks, but wrote the audit row with an empty actor and then `UPDATE … SET actor_id = NULL`, so no approver id was ever in the DB — the assertion could not fail (the Tester's "no-actor-id not mutation-proven" gap). | Fixed: the test now seeds a real user and writes the audit row with `actor_id = 'restart-approver-91'`, then asserts that id is absent from meta.json. Mutation (repo selects `actor_id` into Platform + sanitizer bypassed) turns it red; restored → green. |
| 2 | Low | Extra accepted mechanism (`"x"`) mutation survived (Tester gap). | Fixed: `TestSanitizeRestart_OnlyKnownMechanismsPass` (near-miss and arbitrary values must map to `other`); the `"x"` mutation now fails it. |
| 3 | Nit | `internal/data` import sat in the stdlib import group in `issue_report_page_test.go`. | Fixed (moved to the project group). |

No High findings.

## Verification (reviewer, after fixes)

- `gofmt -l internal/` clean; `go vet` on the four packages clean.
- `go test -count=1 ./internal/data ./internal/issuereport ./internal/cloudsync ./internal/pages` — all ok (non-race).
- `golangci-lint run` on the four packages — 0 issues.
- `guard-data-access.sh`, `guard-fixed-dates.sh` — green.
- Race run: started by the orchestrator, not re-run here.
- Not done: a driven POST + multipart inspection on a running till (covered by
  the pages and cloudsync tests).

Pre-flight: help topic `web/help/en/bug-reporting.md` updated (prose only — no UI changed, so `make docs-shots` n/a); `reference/` updated (ut-docs `issue-report-v1.md`, `app-data-inventory.md`); `en.json`/`en.meta.json` n/a (no new key); `README.md` n/a (not stale); cloud mirror n/a (no file in `cloud-mirror-files.txt` touched, wire field set unchanged); review record — this file; follow-ups — none.

## Verdict

**Pass** after fixes 1–3. Deferred: none.
