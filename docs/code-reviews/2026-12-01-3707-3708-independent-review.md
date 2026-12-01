# Independent review: logbook #3707/#3708 (core)

Reviewers: Opus 5.5, independent of the authors (Fable unavailable until 2 Dec 04:00). Dev fixes: Sonnet 5.5, TDD.
Pre-flight: diffs read in full across ut-docs#7492, ut-cloud#1225, universal-till#2838, plugin#3; build/vet/tests per repo; TDD claims re-verified by revert-in-copy; no os.MkdirAll / paths.Data violations; no real shop names.

## Findings and triage
- F1 important FIXED (plugin src/store/retention.go): cutoff was now-N years; DE (§147(4) AO), TR (VUK 253) and UK count from the end of the period, so records went up to 12 months early. Cutoff is now 1 Jan of (current year - N), 00:00 UTC; boundary tests 31 Dec / 1 Jan; archive and last-entry dates tested independently.
- F2 important FIXED (plugin manifest): "*": 6 beat keep_years 10, so FR (10), NL/AT (7) would lose records early. "*" removed; unlisted countries use keep_years (10). Pending a legal (Fable counsel) check of the figures.
- X6 important FIXED: UK periods run from the financial year-end (unknown to us), so GB is 7 calendar years (6 + at most one FY offset) in manifest, code, docs.
- X8 important FIXED (core internal/db/plugindb/manager.go UninstallRetained): uninstall hold was uninstall date + N; now held through 31 Dec of (uninstall year + N) (RetainUntil = 1 Jan of year+N+1, callers compare with Before). Needed because TR now resolves to 5.
- F3 minor FIXED (docs): an older till rejects the plugin signature (re-encoded manifest), it does not "ignore the map"; plugin min_pos_version must be the core release that ships the field.
- X9 minor FIXED (docs): ADR-0149 approved figure restored; change recorded as dated "Amendment 2026-12-01" (ADR-0007).
- M1/X7 minor FIXED (plugin scripts/validate.sh): "*" inside a double-quoted python string crashed instead of printing the FAIL.
- F4 minor DEFERRED: large main receipts can push the replica view past the 256 KiB view cap; plugin treats that as "older core" and hides main receipts silently.
- F5 minor DEFERRED: country unset at first purge pins 10 years (keeps too long, loses nothing).
- ut-cloud#1225 manifest-contract-guard red: expected; it builds against universal-till main, which lacks the field until #2838 merges. Merge order: core #2838, then rerun and merge ut-cloud#1225, then docs#7492, then plugin#3.

## Verification
Core: build/vet clean; plugindb tests incl. new TestUninstallRetainedHoldsToYearEnd (fails without fix). Plugin: gofmt, vet native+wasip1, go test, build.sh, validate.sh ok; mutants 5/7 then T4 rows added. ut-cloud: signing tests pass against the core branch. Docs: merge of main resolved (plugin-views.md keeps main ui.settings.test.ask first, then sales.receipts.main.v1, then Not yet shipped); guard-adr-index + gen-docs-index --check ok.
Flag-off paths: purge never runs when off, dry run never deletes, receipts 404 when sync.receipts_to_replicas is off, only a paired till sync key accepted.

## Verdict
APPROVE. Purge and receipt sync stay default off; plugin unpublished. Owner: legal check of DE 10 / TR 5 / GB 7 / default 10 before enabling the purge.
Full notes: temp/fable-review-finished/{review-logbook,review-fixes,tester,final-verify}.md (local).
