# Review: dynamic reports, the Reports library on the till (ut-docs#7947)

Date: 2026-12-22. Lane: debug mode (interactive session on the Mac debug stack, owner-approved behaviour), fast finish.

Author: Claude Opus 5.5 (debug session). Reviewer: to be filled in by the Reviewer (independent, fresh context, a different model from the author).

Diff reviewed: universal-till, branch `debug/dynamic-reports`, `git diff origin/main...HEAD` (117 files, about 10,000 added lines). Linked work in other repos (not part of this record): ut-docs ADR-0280 and the report contracts (branch `debug/dynamic-reports`), ut-cloud, ut-my-shop and ut-admin-app branches of the same card.

## What changed

1. **`reportspec/`, a nested Go module** (the shared report engine; ut-cloud will require it by tag). A report is data: a `Definition` (id, version, title, plans, shop types, catalogue version, print styles) with a declarative `Spec` (dataset, measures, group-by, period, sort, limit). No SQL in a spec. The module holds the catalogue of datasets and measures, validation, period windows, the engine that runs a spec over facts, the print layout (receipt and A4), the paid-plan floor and the plugin entry shape. `reportspec/VERSION` is 0.4.0. `scripts/ci/reportspec-tag.sh` and `.github/workflows/reportspec-tag.yml` cut `reportspec/vX.Y.Z` on merge to main (a copy of the catimport flow, ADR-0164, plus the first tag). `ci.yml`'s build job builds, vets and tests the module.
2. **Built-in report templates** in `reports/templates/*.json` (eleven files, packed into the build, `reports/README.md` says how to add one). `go test ./reports/` validates every file.
3. **Storage**: migrations `171_report_definitions.sql` (table `report_definitions`, key `(source, id)`) and `172_report_definitions_print.sql` (column `print`; drops the cached built-ins so they are seeded again). Checksums pinned in `internal/db/shipped_migrations_test.go`; `reimport_manifest.go` updated. Repositories: `internal/data/report_definitions_repo.go`, `report_facts_repo.go`, `stock_facts_repo.go`, staff additions in `sales_aggregate_repo.go` and `pos_repo.go`.
4. **`internal/reportlib`**: the till's library (built-in, shop and plugin sources), fact loaders for every dataset from the till's own day rollups and stock, the report feed from the cloud, the status of each report (runnable, needs a till update, needs plan X).
5. **Screens** (`internal/pages/reports_library.go`, `reports_library_print.go`, `report_plugins_feed.go`; templates `reports_tab_library.html`, `reports_library_chips.html`, `reports_library_result.html`, `reports_library_lines.html`, `report_print.html`): a **Reports library** tab on Reports, the report list as chips with the chosen one marked, period presets and custom dates, group-by, Sales by staff with a per-person line list, printing on the receipt printer or A4, dates in the shop's date format (`internal/httpx/dateformat.go`).
6. **Day-end**: BY STAFF on the Z report, on screen and on paper (`eod_api.go`, `reports_tab_eod.html`); staff kept on replayed sale lines.
7. **Plugins**: a `report` manifest entry (`internal/plugins/manifest_report.go`, verifier and installer changes) so a report plugin delivers definitions.
8. **Cloud sync**: staff figures in the uploaded sales aggregates, the report feed and the till's own id (`internal/cloudsync/*`).
9. **Strings and manual**: new `reports.library.*` and `reports.eod.*` keys in `web/locales/en.json` with `en.meta.json` entries; `web/help/en/reports.md` (Reports library, Print a report, Sales by staff, BY STAFF on the Z report, staff sales in cloud reports) and `web/help/en/staff.md`; README feature line.
10. **Owner fix during the gate (commit `9fbde0c32`)**: in Sales by staff the lines panel is headed with whose lines it shows ("Alex · lines …", "No one chosen · lines …"), and the tapped staff button is the selected one (chip tick and `aria-current`, sent again out of band with the lines); "No one chosen" is marked only when it was tapped. Test: `TestReportsLibrary_ManagerRunsSalesByStaff` (red first). The Day-end BY STAFF table has no drill-down, so nothing changed there.

## Gate results (local, before the push)

Run on the Mac on 2026-12-22 and 23, after merging `origin/main` (`b9af95008`, v0.44.6 release notes only; no conflict, no migration number taken by main: 171 and 172 stay ours). The Mac was heavily loaded by other sessions for the whole run, so times are long.

| Step | Result |
|---|---|
| `gofmt -l .` | clean |
| `go build ./...`, `go build -tags devplugins ./...` and its tests | pass |
| `go test` for every package except `internal/pages` and `internal/plugins` (`-timeout 20m`) | pass |
| `go test -timeout 20m ./internal/pages` | pass |
| `go test -timeout 25m ./internal/plugins` (alone) | pass (23.5 min) |
| race set (`enroll`, `logging`, `netreach`, `app`, `server`) | pass |
| `internal/pages/...` under `en_GB` and `de_DE` locales | pass |
| `internal/pages` `-shuffle=1791386291628608919` | pass |
| `internal/pages` `-shuffle=22` | **failed once, fixed**, then pass (see below) |
| TSE build-tags job (`tsecryptovision tsesim`, `-race`) | TSE_RESULT_PENDING |
| `golangci-lint run ./...` (root, `catimport`, `reportspec`) | 0 issues |
| `shellcheck scripts/ci/*.sh` | 0 issues |
| `reportspec`: `go build`, `go vet`, `go test` in the module | pass |
| `reportspec-tag.sh` and its workflow | read against `catimport-tag.sh` (same flow plus the first tag); shellcheck clean. Not run: it pushes a tag, and it runs on main only |
| Every step of `ci.yml`'s `build` job (229 run steps) | pass. Ten of them cannot run on macOS (BSD `sed`/`date`, PyYAML, `apt`) and were run in a Linux container, where they pass |
| docs-shots guards | pass after the regeneration below |
| Playwright Chromium, all projects, with the German overlay (2,573 tests, CI retries) | 2,549 passed, 16 skipped, 5 passed on a retry, 3 failed. The 3 are two known unstable specs, shown unstable on clean `origin/main` too (below) |
| Playwright WebKit phone and zoom config | 338 passed |
| German render audit (`UT_LOCALE_AUDIT_STRICT=1`, base `en.json` from main) and German length check at 1024x600 | pass |

Fixed during the gate:

- **Owner bug** in Sales by staff (item 10 above), commit `9fbde0c32`.
- **`TestUnsignedSend_EnablingNeedsTheServerIssuedTokenForThatHost` failed under `-shuffle=22`.** It refused any `hx-post=` on the whole page, and the page's status bar can carry a chip that posts (update ready, release notes) depending on what earlier tests left in the process. The new tests of this branch change the shuffled order, which showed it. The test now reads only the confirm form. Not a product change.
- **docs-shots**: regenerated in a Linux container (`e2e/scripts/docs-shots.sh`, 276 shots passed). No existing screenshot shows the changed part of the Reports page, so only `manifest.json` changed (topic hashes of `reports` and `staff`, new surface files). Not committed: `reports-payees.png` (its only difference is today's date in a date field) and `hardware-tse.png` / `cloud-signing-connect.png` (the container rendered "Not available on this till"; unrelated to this change). There is no screenshot of the Reports library tab in the manual yet.

Not this branch (shown on clean `origin/main`, worktree at `b9af95008`):

- `record-dialog-lock-status-reachable-6125.spec.ts` ("scrolls to its last card by wheel and by touch swipe"): failed 3 of 3 tries in the full run; alone, the `auth` project passes on the branch with this spec passing on a retry, and the same happens on clean main (one test of the same group passed only on a retry).
- `shell-listener-race-2869.spec.ts` ("two responses released back to back land on the second page"): repeated 8 times with no retries, it failed 3 of 8 on the branch and 2 of 8 on clean main.
- `TestChannelOrderVendoredSchemaIsCurrent` and `TestVendoredSchemaIsCurrent`, and `guard-sdk-hostfns.sh`, compare with the sibling ut-docs checkout, which on this Mac sits on an old branch. Against ut-docs `origin/main` (what CI checks out) all three pass.

Left for the Tester and Reviewer: there is no Playwright spec for the Reports library tab (Go handler tests and a driven run on the debug till cover it). The contract (Pact), bundled-plugins, desktop, Windows, Android and iOS jobs were not run locally; this change does not touch their inputs.

## Findings

To be filled in by the Reviewer.

| # | Severity | Where | Finding and failure scenario | Outcome |
|---|---|---|---|---|

## Checked and found correct

To be filled in by the Reviewer.
