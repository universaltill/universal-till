# Review record: payee-only till user (ut-docs#7247), universal-till #2808

The full Fable review (findings F1-F12, conditions C1-C12, tests T1-T22) is `ut-docs/code-reviews/2026-11-28-adr0063-payee-fable-review.md` (original: `temp/adr0063-payee/fable-review.md`). Verdict: APPROVES WITH CONDITIONS.

## Resolution record (Dev, 2026-11-28)

Implemented in universal-till #2808 (branch `feat/7247-payee-only-till-user`) and ut-docs #7276
(branch `docs/7247-payee-only-till-user`). Status of ADR-0063 Amendment 1 stays PROPOSED until
the owner marks it Accepted after approval.

| Condition | Resolution |
|---|---|
| C1 | Admin-bundle prune keeps a payee that `worker_allocations` or its archive names; a kept payee's username is released when the bundle brings the same key. T12. |
| C2 | `ListActiveUsersWithPIN` and `LookupSession` exclude `role = 'payee'`; `SetUserRole` refuses target `payee`; bundle apply lands payees inactive and PIN-less and never flips a row to or from `payee`; `HasPermission` hard-denies. T1-T6, T7, T21. |
| C3 | `EnsurePayeeAudited`: row and audit row in one transaction, empty audit payload, `ON CONFLICT DO NOTHING` insert. T10. |
| C4 | `ListUserViewRows` leaves payees out. T9. |
| C5 | `sameOriginRequest` on the POST; core-worded confirmation (`reports.tips.payee_confirm`). T11 + template test. |
| C6 | NFC and 80-rune cap in the repo; 409 when the name equals a till user's display name; reuse notice shown. T16-T18. |
| C7 | Audit actor filter leaves payees out (T8); ADR text per 4a; contract and help updated. |
| C8 | ADR section 4b added (ut-docs #7276). Remove payee / Correct name NOT built here: follow-up card ut-docs#7306 (blocks the next release tag). T13-T15 move with it. |
| C9-C12 | Not in scope. C9 partly done (conflict-safe insert, translated 403/409/400 sentences). T22 (C10) later. |

## Test names (this repo)

- T1-T3, T21: `internal/auth/payee_never_login_test.go` (`TestPayeeForcedActive_*`, `TestPayeesDoNotCountAsLoginCapable_FirstBootStillOffered_T21`)
- T4, T5, T6, T9, T10, T12, T16, T17: `internal/data/auth_repo_payee_review_test.go` (`TestFableT*`)
- T7, T8, T10 (handler), T11, T17 (handler), T18, T20, C5 template test: `internal/pages/tips_payee_review_test.go` (`TestFableT*`, `TestFableC5_*`)
- T13-T15: with the follow-up (ut-docs#7306). T19: no test by design. T22: later (C10).
