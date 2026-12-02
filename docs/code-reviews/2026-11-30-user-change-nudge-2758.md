# 2026-11-30 — User-change nudge and pull-time session revoke (ut-docs#2758, epic #2731)

Combined Reviewer (Opus, standing in for Fable, which was at its limit), independent of Dev and Tester. Branch `feat/2758-user-change-nudge` (7cae4501a), not pushed.

Pre-flight: till user-visible behaviour → `web/help/en/users.md` section updated (this review clarified it is per till); `make docs-shots` deferred to a Linux/CI runner (macOS fonts refused, `run-docs-shots-guard.sh` still flags `en/users`); new `en.json` keys → `en.meta.json` updated, English only; ADR-0115 §3 amendment staged in the ut-docs worktree (uncommitted, separate PR); `reference/till-user-directives.md` "owner gate" wording deferred to that same ut-docs PR; CHANGELOG updated; README n/a (no README claim changed); no plan/price, no plugin type, no migration.

## What shipped
- Till setting `sync.user_change_nudge` (default `false`, per-till under `sync.`, tier sensitive, not remote-writable), Settings card + `POST /api/settings/user-change-nudge` (manager-gated via `canPerform("settings")`, audited, refused in demo).
- `Deps.NudgeUserChange`: setting on → `NudgeLink(ScopeAdmin)`; nil-link safe; called after commit at users page (create, PIN, active, role, promote), `/api/pin/change`, `/api/sync/users/apply` (4 ops), applied cloud user directives, cloud role save/delete, permission matrix POST.
- Replica: `AdminApplyResult.ChangedUserIDs` from `changedUserSignIns` (read in the apply tx before prune/upsert; pin_hash, is_active, role, or removed; payee flips skipped); `revokeChangedUserSessions` after commit, gated by the setting, ids-only audit `user_sessions_revoked_by_pull` and a count-only log line.

## Verification (re-run by the Reviewer)
- `go build ./...`, `go vet ./internal/pages ./internal/data` clean.
- `go test ./internal/pages -run 'TestUserChangeNudge|TestPullRevoke|Settings|Golden|Nav'` ok; `go test ./internal/data -run 'ReportsUsersWhoseSignInChanged|Admin'` ok.
- Tester's five mutations (revoke call, nudge call, nudge flag, revoke flag, pin_hash compare) accepted as evidence; checked their tests read the right expected values.
- Read: bundle carries `pin_hash` as text (`scanGenericCols` turns `[]byte` into string; `users` has no `skipCols`), so an unchanged pull compares equal and revokes nothing (test `a pull with no user change`). `ApplyAdminWithResult` runs only when `!out.Data.Unchanged`.

## Findings
| # | Sev | Finding | Status |
|---|---|---|---|
| F1 | Medium (flag-on only) | `changedUserSignIns` lists every local user absent from the bundle as "removed". `deleteMissing` retires an FK-blocked user in place (`is_active = 0`, username mangled) and never deletes it, and the bundle never carries it again, so that row is reported on **every** later applied pull: a pointless revoke plus one `user_sessions_revoked_by_pull` audit row per admin change, forever, and a misleading "signed out N user(s)" log. Fix: count an absent row only when it is still active. | **Not fixed** — test written red (`TestChangedUserSignIns_RetiredRowAbsentFromBundleIsNotAChange`, fails with `[u-retired u-live], want [u-live]`), but the `skill_gate.py` hook refused the Reviewer's code edit (it did not see the loaded `Skill(dev)` in this subagent's transcript). Test + 3-line fix saved in `temp/epic-users-pins/review-fix-till-retired-user.patch`; must land before merge. |
| F2 | Low | Help text said "set per till" without saying both sides need it: the main till's switch gates the nudge, each additional till's switch gates its revoke. Turning it on only on the main till signs nobody out elsewhere. | Fixed (help prose, this commit). |
| F3 | Low (test gap) | `POST /api/settings/user-change-nudge` has no handler test (cashier 403, on/off persisted, audit row). | Not fixed (same hook); add with F1. |
| F4 | Info (accepted) | Race: a pull whose bundle was dumped before a write-through it then overwrites (pre-existing stale-bundle window) now also revokes the user once; and a login whose PIN check read the old hash just before the apply committed can insert its session after the revoke. Both converge on the next pull; no wrong user is locked out. |
| F5 | Info | ADR-0086 wording: diff uses "main till"/"additional till" only; no master/slave. PIN/hash: no log/audit line carries pin_hash, PIN or pin_sealed (grep of the diff; test asserts hash absent from logs+audit). |

## Verdict
Flag-off behaviour is unchanged (proven by the FlagOff tests). **Not ready to merge until F1 lands** (patch ready, one test + three lines); then safe to merge dark. Before the setting is turned on anywhere: docs-shots regenerated on CI, the owner's manager-vs-owner decision (ADR-0115 amendment), one real two-till run.
