# Review — additional till asks for a PIN when the main till needs operator proof (ut-docs#7902)

- **Date:** 2026-12-12
- **Branch / PR:** `fix/7902-user-change-pin-stepup` → universaltill/universal-till#3009
- **Docs:** ADR-0115 §1 residual note + `architecture/pos-auth.md`, universaltill/ut-docs#8129 (not docs-first: the 2026-12-04 amendment already named this follow-up)
- **Built by:** Sonnet 5.5 (Dev and fix round). BA, Architect and UX by Opus 5.5.
- **Reviewed by:** Opus 5.5, one round (medium). The reviewer model differs from the author's.
- **Tested by:** Opus 5.5 (separate agent): PASS.

Pre-flight: help topic `web/help/en/users.md` updated (English only); docs-shots regenerated with `make docs-shots` (268 passed): no users-topic PNG changed, so only `web/help/img/manifest.json` hashes are committed; other PNGs that moved locally (menu, plugins, start-your-cloud) were environment noise and were not committed; `en.json` keys → `en.meta.json` (5 new keys, `users.error.main_till_proof_required` softened in place, no placeholder change); ADR → ADR-0115 dated note in ut-docs#8129, no new ADR; settings registry / ut-cloud re-pin n/a; cloud mirror n/a (`cloud-mirror:none`); README n/a; follow-ups → close-out on ut-docs#7902.

## What shipped

With `users.apply_elevation_required` on, a session-allowed user change on an additional till (no PIN typed) used to be refused with "make this change on the main till", and `promote-super-admin` could never succeed there.

- When the main till answers `operator_proof_required` to a request that sent no PIN, the till renders the existing PIN dialog (`.show()`, never `showModal()`) with "Confirm with your PIN" wording, for create, PIN, active, role and promote.
- The retry's `override_pin` goes through `checkStepUp` (same origin, the session still holds the action, the PIN's owner holds it), checked locally first, so a wrong PIN counts against this till's sign-in lockout and never reaches the main till. Only a passing PIN is forwarded as `actor_pin` over the unchanged pinned-TLS `postUsersApply` path, with the PIN's owner as the actor (ADR-0115 decision 2).
- Changes that create, grant or remove `super_admin`, and promote, step up against `permission_management`; PIN and active changes use the same action as the local gate.
- `promote-super-admin` answers through htmx (`X-UT-Response`) instead of a 303; the form uses `hx-confirm` + `data-confirm-ok`.
- The operator PIN is never logged, audited, stored or put in a hidden field (T9 checks logs and response bodies).

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | Medium | `/pin` and `/active` stepped up against `permission_management` when the target was a super_admin, but `checkStepUp` needs the session to hold it and only super_admin does — an admin, whom the local gate and the main till allow, got "Manager or admin required" forever. | **Fixed.** They step up against the same action as any other target. Test `TestUserStepUp_AdminSetsSuperAdminPIN_7902` fails without the fix (re-verified by the orchestrator by reverting the two call sites) and passes with it. |
| M2 | Medium | ADR note and `pos-auth.md` said the till asks "before promote"; the code asks after `operator_proof_required`, like the other changes. The super_admin step-up was undocumented. | **Fixed** in ut-docs#8129 and the help topic. |
| L1 | Low | Any qualifying user's PIN is accepted and that user becomes the actor, while the dialog says "Your PIN". | **Accepted, documented** (ADR note, `pos-auth.md`, help). "Own PIN only" was already out of scope in the design. |
| L2 | Low | `settings.error.main_till_proof_required` was softened to "enter your PIN when asked", but Settings has no PIN box until #8095. | **Fixed:** reverted to the `main` text. |
| L3 | Low | The step-up also runs with the switch off when an `override_pin` is sent (not reachable from the UI). | **Accepted;** comment added in `userChangeCheck`. |
| L4 | Low | Promote's no-JS path now gets a plain-text 403 via htmx. | **Accepted:** matches the other edit-dialog forms; no e2e spec uses promote. |
| N | Nit | Duplicate one-line wrapper. | **Fixed.** |
| N | Nit | No test for a session lacking the step-up action or for lockout; the "PIN echoed" assertion in T1 can't fail (T9 covers leaks). | **Accepted.** |

Note: the dialog's hidden fields carry the *change's* payload (e.g. the new PIN being set for the target), as the existing manager-override prompt already does; the operator's own PIN is never a hidden field.

## Extra verification (Tester)

- Targeted `internal/pages` tests with `-race` (229 s); the full `internal/pages` suite after Dev (495 s); all CI guards that touch i18n, help, dialogs, confirms, RTL, compliance, naming, mail, links, data access, fixed dates, kiosk engine, core neutrality.
- 10/10 mutations killed (step-up removed, PIN forwarded unchecked, promote unchecked, weaker super_admin permission on create/role, no prompt, proof wording dropped in Go/template/retry).
- Driven run in real Chromium against a harness with a real pinned-TLS main mux (flag on) and an additional mux on migrated DBs, real templates/htmx/JS/CSS: set PIN (wrong PIN, Escape, right PIN) and promote (confirm verb, PIN dialog, saved). Screenshots at 1024×600, 360 px and fa (RTL): no horizontal scroll, 51 px buttons, focus to the PIN field and back to the opener. Touch emulated; kiosk mode, German, the on-screen keypad and the 5-failure lockout were not driven. Create, deactivate and role are unit-tested only.
- Pre-existing, not from this change: at 360 px the PIN dialog covers the status row (filed as a follow-up, see the ut-docs#7902 close-out).

## Verdict

Approve after fixes — all fixed; re-verified the M1 test fails without the fix.
