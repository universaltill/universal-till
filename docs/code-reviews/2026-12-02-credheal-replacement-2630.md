# Review: credheal replacement branch (part of ut-docs#2630; replaces PR #2803)

**What shipped:** the net diff of PR #2803 rebuilt as new commits on current main (PR #2803's commit 20df7271 had a corrupted author email and history may not be rewritten). Docs-shots regenerated in the ds-gen container. Not merged: HELD for the owner's offboarding OK (temp/epic-offboarding/report.md).

**Verification:** `git diff origin/main...HEAD` (minus web/help/img) equals the #2803 patch (19 files); `go build`, `go vet`, `go test ./internal/{credheal,cloudsync,offsitebackup,pages}/...` green (one pages run failed once under load, passed on rerun); docs-shots guard fresh; commit authors farshidmirza. Tester: PASS. Reviewer: Opus 5.5 (author Sonnet): APPROVE.

| # | Severity | Finding | Status |
|---|---|---|---|
| 1 | Info | ut-cloud does not yet send `store_purged` / `restorable_until`; only the two new buttons are visible until ut-docs#7259 lands | Accepted, tracked on #7259 |
| 2 | Nit | Chip reads "Download your data" but opens the Tills banner | Accepted |
| 3 | Nit | `20/12/2031` assertion uses local time (fails at UTC+12) | Accepted, CI is UTC |
| 4 | Nit | test name `...ExactlyOneButton` is misleading | Accepted |

Pre-flight: walked PREFLIGHT.md; English-only locale keys with en.meta.json; no secrets; generic names.

**Verdict:** APPROVE for code; merge only after the owner's offboarding OK.
