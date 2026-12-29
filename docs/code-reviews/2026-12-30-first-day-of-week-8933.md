# First day of the week per shop, with a default per country (ut-docs#8933)

Branch `feat/8933-week-start`. Written by Claude Sonnet; reviewed independently by Claude Opus 5.6 on 2026-12-30.

## What ships

- Shop-wide setting `reports.week_start` on Reports > Day-end. Unset follows the shop's country: Sunday for US, IN, PK, SA, PT and QA, Saturday for IR, Monday for the rest.
- The Week period, the "This week" chip, the report library's this week, last week and group by week, and the order of the weekday chart follow it.
- `reportspec` 0.5.0: `ResolveWeek` and `Window.WeekStart` are new; `Resolve`, `Run` and `RunUpTo` keep their signatures and Monday weeks. The bump is needed because the module's source changed.

## Findings

1. **Medium, fixed.** `internal/pages/reports_page.go`: when the clocks skip midnight on the day a week starts, `time.Date` can answer 23:00 on the day before. In the Azores (Portugal, now Sunday weeks) the week of Sunday 2026-03-29 ran from Saturday 28 March to Friday 3 April. The arithmetic was older, but the Sunday default put the week boundary on the day the clocks change. Dates are now counted in UTC and each end is placed in the shop's zone on its own (`calendarWindow`, `wallClock`). Day, month and year windows use the same code. Test: `TestCalendarWindow_MidnightSkippedByClockChange` (Azores, Beirut, Lisbon, New York, a year of anchors).
2. **Medium, accepted (principal architect's decision 3).** Tills already set to US, IN, PK, SA, PT or IR get other weekly figures on upgrade without choosing it. Weeks are computed when read, so past and current weeks stay comparable; day totals, Z reports, months and years do not move; choosing Monday restores the old weeks. The help page names the defaults and says past weeks are regrouped, but not that an update changed them. The release note must (text below). Whether a live shop is in one of these countries was not verified.
3. **Low, accepted.** A POST to `/api/settings/eod` without `week_start` clears an explicit choice, like `business_day_start`. The only caller is the Day-end form, which always sends the field, and the PIN retry replays it. The cloud cannot write the key (`cloudSetTillSettingCond` refuses a key that is not remote-writable), and a joined till sends only the keys of its own form.
4. **Low, accepted.** `reports.week_start` is reported to the cloud but not writable from my., unlike its neighbours since ut-docs#8963. The registry, the catalogue test and the pinned wire list agree. An unset value is reported as `""`, so ut-docs#9018 must apply the country default in the cloud.
5. **Low, open.** my. and cloud reports still use Monday weeks, so the two differ for a Sunday shop. The help page says so; tracked on ut-docs#9018.

## Checked without a finding

- No other code in the till groups by a Monday or Sunday week. `internal/alerts` compares equal weekdays. No dataset can filter on the week, so no saved filter breaks.
- Weeks across a year end; all windows for a Monday shop equal the old arithmetic.
- Qatar is Sunday in the table and pinned by a test. The Unicode data says Saturday; the question to the wholesaler is on ut-docs#8880.
- An older main till accepts the key from a newer joined till: `reports.` is a shop-wide prefix there too.
- `MinTillVersion` 0.48.1: v0.48.0 is tagged on main without this change, so the next patch is the first release that can carry it.
- Both ut-cloud mirror files are byte-identical to the till's; ut-cloud tests for `claims`, `tillsettingscontract`, `shoptypes` and `api` pass.
- Three new English strings with meta; nothing hard-coded.

## Verification

- Ten deliberate breaks of the submitted code in a scratch copy, each red in the expected test, restored: week start in `ResolveWeek`, in `derive`, in the weekday sort, in the report library; Qatar's row; setting over country; `/reports` week arithmetic; the elevation replay field; the saved key; the weekday bar order.
- Four breaks of the review fix, each red: the skipped-midnight step, the week start, the end taken as start plus seven days, and `businessDateFor`.
- With `TZ=UTC`: `reportspec`, `internal/data`, `internal/reportlib`, `cmd/gen-settings-registry` pass. `internal/pages`: the full package passes with the fix in place.
- The week tests also pass on the submitted code in Azores, Beirut, New York and London time, which is why they did not show finding 1.
- Guards: i18n, i18n-meta, help-topics, help-drift, core-neutral, data-access, fixed-dates, docs-shots pass. The docs-shots record for `reports_page.go` was refreshed with `update-docs-shots-surface-hash.sh`: the fix changes no rendered pixel.
- Not run: `-race`, Playwright, `golangci-lint`, a real device.

Pre-flight: help topic `web/help/en/reports.md` updated; screenshots updated (manifest only); `en.json` and `en.meta.json` updated; settings registry and shop template classes updated; ut-cloud mirror updated (own PR, after this one); README n/a (does not describe report weeks); `reference/` n/a (no page describes report weeks, per the architect's note); ADR n/a (existing pattern); release note deferred to the release that carries this (text below); my. and cloud reports deferred → ut-docs#9018.

## Release note text for the next release

> **Weeks start on the day usual in your country:** Weekly reports now start on Sunday in India, Pakistan, Portugal, Saudi Arabia and the United States, and on Saturday in Iran. If your shop is there, this week, last week and past weeks show other totals after this update; daily, monthly and yearly figures do not change. To keep Monday, choose it under **Reports**, **Day-end**, **Week starts on**. In every country the busiest-days chart now begins with the first day of your week.

## Verdict

Merge with the fix above, once CI is green and the ut-cloud mirror PR is linked.

## After the verdict: CI finding (2026-12-30)

`desktop-shell` failed on the dead-code baseline: `reportspec.Resolve` had become a wrapper with no caller outside tests, in the till and in ut-cloud (which pins reportspec v0.4.0 and never called it). The baseline may not grow in a feature PR, so the wrapper is removed from the module and kept as a test helper (`reportspec/resolve_monday_test.go`); the tests that pin Monday weeks are unchanged. `ResolveWeek` is the one entry point from 0.5.0. Not seen by the reviewer; `reportspec` and `internal/reportlib` tests pass, `go build ./...` is clean.
