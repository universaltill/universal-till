# 2026-12-03 — Reports "Net" excludes tax (ut-docs#7774)

Pre-flight: till user-visible behaviour: `web/help/en/reports.md` updated (Net definition under the overview, shift X report Net line, day-so-far audit wording; one sentence reworded in review), `make docs-shots` run in review: only `web/help/img/{en,fa,ar,tr}/reports.png` kept (the Net KPI tile now shows £12.51 instead of £13.30 on the seeded month) plus the `web/help/img/manifest.json` re-pin of `reports.md`, `reports_page.go` and `shift_x_report.html`; every other PNG was render noise and was reverted; `guard-docs-shots.sh` passes; `reference/`: n/a (no reference page defines the Reports Net figure); README: n/a (no claim changed); `en.json`: no key added or changed (`reports.net`, `reports.eod.net`, `reports.zpaper.net` keep the label "Net"/"NET"; they sit in the meta baseline); migration: none; stored/exported/audited data: unchanged (pinned by test); schema/auth: none; review record: here; follow-up: F1, F2 below. Commands: `go build ./...` ok, `go vet ./internal/data ./internal/pages` ok, `gofmt -l internal/` clean, `go test ./internal/data ./internal/pages -run 'Report|EOD|Eod|ShiftX|XReport|Net|Refund' -timeout 20m` ok (both packages, after the review fixes), `go test ./web/...` ok, guards docs-shots, help-topics, help-drift, i18n, i18n-meta, rtl-logical-css, data-access, fixed-dates, compliance-claims: all pass.

## What shipped

Branch `fix/7774-reports-net-excludes-tax` (commits 33abe61d, add806e9, plus the review fixes below, uncommitted for the orchestrator).

- `internal/data/report_net.go`: `DisplayNet(netAfterRefunds, taxNet)` = gross − refunds − (tax on sales − tax on refunds), the one definition of the displayed "Net"; `EODReport.DisplayNet()` (from the archived `net` + `tax_net`, so reports archived before the change render the same way) and `XReport.DisplayNet()`.
- `RefundsByWindow` also returns the refunds' `tax_total` (stored positive on return rows), so the Reports KPI tile subtracts tax on sales net of tax on refunds; `GrandTax` (the Tax tile) stays sales-only.
- Display surfaces switched to `DisplayNet`: Reports Net KPI tile, Day-end (EOD) archive rows (single day and range), the EOD done message, the Z / day-so-far X slip `NET` line (`buildEODDoc`), the shift X report screen and slip.
- Unchanged on purpose: `EODReport.Net` / `XReport.Net` (archive `content_json`, `EODClosesForExport`, the EOD and day-so-far audit payload `net`, shift X JSON `net_minor`) keep meaning gross − refunds. No migration.
- Tests: `report_net_7774_test.go` (table + archived pre-7774 JSON), `eod_net_stored_unchanged_7774_test.go`, new KPI tests (tax-inclusive, tax-exclusive sale, refund tax deducted, discount not double-counted, negative net), done message, Z doc NET line, shift X screen/slip; existing expectations (BuildEODDoc, Cancellations, X golden, tax bands, print labels) recomputed.

## Review (Opus 5.5, independent; author Sonnet)

Verdict: **ship** with the fixes below applied.

| # | Severity | Finding | Outcome |
|---|---|---|---|
| R1 | Medium (CI blocker) | `guard-docs-shots.sh` failed on the branch: `reports_page.go`, `shift_x_report.html` and `web/help/en/reports.md` changed since the manual's screenshots, and the `en/reports.png` screenshot shows the Net KPI tile, whose value this change alters (a real pixel change, so the surface-hash escape hatch would have been wrong). | **Fixed.** `make docs-shots` (240 passed); kept `{en,fa,ar,tr}/reports.png` (Net £13.30 → £12.51 on the seed data: 13.30 − 0.79 tax) and the manifest re-pin; reverted the other ~235 PNGs (re-render noise, no change from this card). Guard passes. |
| R2 | Low | Shift X report screen listed Net above the "Tax (after returns)" row it subtracts, while the slip prints Sales, Refunds, Tax (net), NET (tester's optional point). Reading top to bottom on screen the figures did not add up in order. | **Fixed.** `web/ui/partials/shift_x_report.html`: Tax row moved above Net, same order as the slip and the Z. The e2e `shifts-x-report-5797` only pins the first row (Sales); Go tests re-run green. |
| R3 | Low | Help: "revenue minus refunds minus the tax on them" — "them" reads as the tax on the refunds only, the opposite of what is subtracted. | **Fixed.** "revenue minus refunds, minus the tax on your sales (less the tax given back on refunds)." |
| R4 | Info | A reprint of a Z archived before this change now prints NET ex-tax, while the original paper slip printed gross − refunds. The stored figures are unchanged and every component line (Sales, Refunds, Tax (net)) is identical, so the slip still reconciles; the help says older reports show the new figure. | Accepted (BA/architect decision; derived display only, archive is write-once and untouched). |
| R5 | Info | A multi-purpose voucher's face value sits in `sales.total` (0 % liability, not revenue), so it is in Gross and therefore in the displayed Net, but not in the article-group Net columns. Pre-existing for Gross; BA listed it as out of scope. | Accepted; parity of MPV / service charge with the article-group columns stays on the BA's deferred list. |

Checked and correct:

- Arithmetic in both pricing modes: `sales.total` is the customer-paid gross in both (`internal/pos/sales.go`: exclusive adds `taxTotal` on top), `tax_total` is the full tax including service-charge tax, so gross − tax is ex-tax in both. Discounts are already out of `total` and are not subtracted again (tested). Tips are never in `total`.
- Refund tax sign: returns are written through the same `pos.SaleInput` path (`refund_page.go`, `SaleType: "return"`) with positive `total`/`tax_total`; EOD/X compute `TaxNet` as sales tax − return tax (`ELSE -tax_total`), and the KPI tile mirrors that with `grandTax - refundTax`. Negative net (refunds > sales) still renders red (tested).
- KPI window: `SalesByDay` and `RefundsByWindow` use the same `[from, to)` `created_at` window, so sales tax and refund tax cover the same period.
- Multi-day ranges: range rows read the same archived `net`/`tax_net`, whose `tax_net` is already netted over the range.
- Every displayed "Net" bound to the report figure now goes through `DisplayNet` (grep of `web/ui` and `internal/pages` for `.Net`/`GrandNet`); remaining `.Net` uses are the stored/audited payloads (`eod_api.go:991`, `eod_day_x.go:157`, `shift_x_report.go:242`), per-tender in − refunded, and per-band/article ex-tax columns — all correct as they are.
- No stored, exported, audited or synced data changed (`TestEOD_StoredNetStaysGrossMinusRefunds_7774`); no migration; SQL stays in `internal/data`; money via `money.Money` at the helper; no new user-facing strings; no CSS change; no file writes or paths added (the two recurring bugs: n/a).

## Extra verification

- TDD re-checked inline in one turn (file copy to the scratchpad, `git diff --quiet` confirmed restore): with `DisplayNet` returning `netAfterRefunds` unchanged, `TestDisplayNet_Table_7774`, `TestDisplayNet_ArchivedPre7774JSON`, the done-message, Z doc NET, stored-net and five KPI tests fail; restored, all pass.
- Tester's 9-mutation check (M0 identity helper, M1 tile, M2 day row, M3 Z doc, M4 done message, M5 X slip, M6 X screen, M7 refund tax 0, M8 stored net changed): every mutation killed by at least one test.
- Tester's real run at 1024×600: one day with 2 sales and a £1.00 (ex-tax) refund showed **Net £11.12** on all five surfaces (KPI tile, Day-end row, done message, day-so-far X / Z slip, shift X report); the archived report kept `net` 1290 and `tax_net` 178 (1290 − 178 = 1112), i.e. storage unchanged.

## Deferred

- F1 (cross-repo, ut-cloud): the cloud-printed report Net columns and the cloud net-sales aggregate are still gross − refunds; they should adopt the same ex-tax definition or be relabelled. Card to file.
- F2: `dateRangeSummary`'s stored `net` (`internal/data/pos_repo.go:2895`, the calendar-day/range path) has no test pinning it to gross − refunds the way `dateRangeSummaryInstant`'s is pinned; add one so a later "fix" there cannot silently change archived/exported meaning.
- MPV / service-charge parity with the article-group Net columns (R5), from the BA's out-of-scope list.
