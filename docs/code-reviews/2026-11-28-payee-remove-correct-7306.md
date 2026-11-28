# Review record: Remove payee and Correct name (ut-docs#7306)

**Status: review pending. The combined Reviewer fills this record.** Dev did not review this change.

Scope: ut-docs#7306 plus Fable re-check items R3, R4, R5 of
`ut-docs/code-reviews/2026-11-28-adr0063-payee-fable-review.md` (ADR-0063 Amendment 1).
Docs PR: ut-docs#7316 (ADR, contract). Branch: `feat/7306-payee-remove-correct`.

## What Dev built (for the Reviewer to check, not a verdict)

- `internal/data/auth_repo.go`: `CorrectPayeeName`, `RemovePayee` (row + audit row in one tx, empty audit payload), `ManagedPayees`, `PayoutWorkers`, `IsRetiredPayee`; `UserRow.Retired`.
- `internal/pages/tips_payee_manage.go`: `POST /api/reports/tips-payees/{id}/name` and `/remove`; same-origin, `user_management`, refused on a till that follows a main till.
- Tips tab: "Payout-only workers" card, `UT.confirm` dialogs naming the verb, retention warning when allocations name the payee; the payout form's worker list leaves retired payee rows out (R4), the Worker filter keeps them.
- R3: confirm sentence names the reuse rule, the answer returns the stored name. R5: function replacer for `%s`, `set_user_pin` case in T7.

## Tests

`TestT13_*`, `TestT14_*`, `TestT15_*`, `TestR4_*` (internal/data/auth_repo_payee_7306_test.go); `TestT13_*`, `TestT14_*`, `TestT15_*`, `TestPayeeManage_*`, `TestR3_*`, `TestR5_*` (internal/pages/tips_payee_manage_test.go); `TestFableT7_CloudDirectivesPayeeWritesRefused` (set_user_pin case added).

## Reviewer findings

_To be filled._

Pre-flight: pending.
