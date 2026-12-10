# Review: payee-aware actor and payout-target validation (ut-docs#7309)

- **Date:** 2026-12-10
- **Card:** universaltill/ut-docs#7309 (part of #3691), Fable T22 / F11
- **Branch:** `fix/7309-payee-aware-actor-validation`; docs first in ut-docs `docs/7309-payee-aware-actor-rules`
- **Roles:** BA + Architect (Opus), Dev (Sonnet), Tester (separate agent), Reviewer (Opus, independent of the Sonnet author)
- **Pre-flight:** help topic `web/help/en/reports.md` updated (payout worker list); en.json key → `en.meta.json` updated (2 keys, English only); ADR-0063 Amendment 1 + `reference/contracts/tips-suggest.md` + `shift-events.md` updated in ut-docs; docs-shots n/a (no layout change, only fewer options in an existing select); README n/a; cloud mirror n/a (no file in `cloud-mirror-files.txt`).

## What shipped
- `internal/data/auth_repo.go`: `IsBuiltInUserID`, `IsActiveOperator` (active, not a payee), `IsPayoutTarget` (non-retired payee, or an active non-built-in user). `PayoutWorkers` filters with `IsPayoutTarget`. No SQL change, no migration.
- Shift open (`shifts_api.go`): an unknown, inactive or payee cashier → translated 400 `shifts.error.cashier_not_operator`, before `pos.OpenShift` (no row, no `shift.opened`). Unknown id was a 500.
- Sync order-status (`sync_orders.go`): a claimed payee/inactive actor → 400 `invalid actor`; an unknown id still falls back to the calling till.
- Payout (`reports_page.go`): non-target → 409 `reports.tips.error.worker_not_target`, inside the transaction, after the existing retired-payee 409. Yüzde usulü Worker filter now reads every user (`FilterWorkers`), so deactivated workers stay filterable.
- Tips suggest drops suggestions naming any non-target.
- e2e: three specs that picked payout worker `index: 1` (system/kiosk on a fresh till) now create a payee through `POST /api/reports/tips-payees` (`ensureTipsPayee`) and select it by id.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| T1 | blocker (Tester) | `money-comma-2925`, `shifts-tips-osk-1272`, `htmx-senderror-1287` picked payout worker by index; a fresh e2e till now lists none | Fixed: helper + select by id |
| R1 | low | A user deactivated on the main but still active on a replica: the main now refuses the tap with 400, the replica applies it locally only and logged it at Debug | Fixed: a 400 from the main is logged at Warn on the replica (`order_status.go`); trade-off recorded in ADR-0063 Amendment 1 |
| R2 | nit | Auth-off till with no real users: payout worker list empty with no hint | Deferred → checklist line on epic #3691 |
| R3 | nit | Retired-payee case asserted only "409 and not the new sentence" | Fixed: also asserts the `worker_retired` sentence |
| R4 | nit | `shifts_api.go` 500 returns raw `err.Error()` | Accepted: pre-existing style of the handler |
| R5 | nit | `shift-events.md` long line | Fixed |
| R6 | nit | ADR wording "everyone allocations name" inaccurate | Fixed: "every user row" |

## Verification
- Named tests (`TestShiftOpenAndOrderStatusRefusePayeeActor_T22`, `TestPayoutTargetRefusesSystemKioskInactive_T22`, `TestPayoutTargetAcceptsPayee_T22`, `TestTipsSuggestDropsNonTargets_T22`, `TestIsPayoutTargetAndIsActiveOperator_T22`) failed before the fix; the Reviewer re-ran the revert→red→restore→green check for 7 guards in an isolated worktree, the Tester separately for 3.
- `-race` on the touched pages tests, `internal/pos`, targeted `internal/data`; full `internal/pages` and `internal/data` without race (Dev); gofmt, build, vet, golangci-lint 0 issues; guards i18n, i18n-meta, data-access, help-topics, fixed-dates.
- Driven run (real binary, temp data dir): payee/inactive/unknown shift open → 400 with the translated sentence (JSON and form), active → 200; tips + yüzde tabs list only the payee and active worker in the payout select, the Worker filter lists all five users; payout to system/kiosk/inactive → 409, to a payee → 200. Not driven: the sync order-status endpoint (needs a paired-till token; covered by handler tests through the real mux).
- e2e specs not run locally (no Playwright deps here); CI e2e is the check.

## Verdict
Ship.
