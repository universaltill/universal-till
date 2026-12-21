# Review — additional till asks for the operator's PIN on a Settings save when the main till needs proof (ut-docs#8095)

- **Date:** 2026-12-12
- **Branch / PR:** `fix/8095-settings-proof-stepup` → universaltill/universal-till (PR linked on the card)
- **Docs:** ADR-0115 §1 dated note (2026-12-12) + `architecture/pos-auth.md`, ut-docs branch `docs/8095-settings-proof-stepup` (not docs-first: the 2026-12-11 amendment already named this follow-up as a residual)
- **Built by:** Sonnet 5.5 (Dev and fix round). BA, UX by Sonnet 5.5; Architect by Opus 5.5.
- **Reviewed by:** Opus 5.5, one round (medium). The reviewer model differs from the author's.
- **Tested by:** Sonnet 5.5 (separate agent from Dev): 8095 tests, mutation checks and guards PASS; full `internal/pages` and `internal/...` runs INCONCLUSIVE in the sandbox (timeouts in an unrelated slow test, proxy-blocked hosts) — CI is the full gate.

Pre-flight: help topics `web/help/en/multitill.md` (item 13) and `web/help/en/elevation.md` updated (English only, no screenshot change: the dialog is the one shipped and shot in ut-docs#7902); `en.json` → one key softened in place (`settings.error.main_till_proof_required`, no placeholder change), `en.meta.json` descriptions updated for it and the four reused `users.proof.*` keys, no new keys; ADR → ADR-0115 dated note, no new ADR; no migration; settings registry / ut-cloud re-pin n/a; cloud mirror n/a (`cloud-mirror:none`); README n/a; follow-ups → epic #2731 lines (below).

## What shipped

With `settings.apply_elevation_required` on, a manager or admin whose session already allowed `settings` typed no PIN, so an additional till's Settings save carried no `actor_pin` and the main till refused it with `operator_proof_required`.

- New `internal/pages/settings_stepup.go`: `settingsChangeCheck` = `checkOrElevate` + a same-origin `checkStepUp(d, r, "settings", pin)` when a session-allowed request on a following till carries a PIN. It replaces `checkOrElevate("settings")` at the Settings save sites and the two `eod_report` sites that save shop settings (they step up against `settings`, the action the main till checks).
- `saveShopSettings` marks a wired, session-allowed request that the main till answered with `operator_proof_required` as promptable; the three `respondSettingsSync*` helpers then render the existing PIN dialog (`.show()` over `#ut-scrim`, never `showModal()`) in "Confirm with your PIN" wording, re-posting the original urlencoded fields.
- The dialog opens only for an htmx request with a safe `*-msg` `HX-Target` (all such targets swap innerHTML), a plain urlencoded form, no PIN already sent, and no secret-looking field (whole-word match on pass/secret/token/pwd/pin/credential/cvv/card/code/otp/passcode/iban, and `key` only combined with another word). Anything else keeps the fallback message.
- A wrong PIN is checked locally first, never reaches the main till and counts toward this till's sign-in lockout. Only a passing PIN goes out as `actor_pin` over the unchanged pinned-TLS path; on an unpinned link the PIN is dropped and no second prompt appears. The PIN is never logged, audited, stored, echoed or put in a hidden field (test covers logs and bodies).
- Unwired screens (fiscal device ×2, update schedule, menu layout, import ×2, ask-staff, receipt designer, cloud staff breakdown) keep "make this change on the main till", now worded so it never promises a PIN box; a shrink-only allowlist in `TestSettingsSavePathsUseStepUp_8095` pins them.
- Switch off, main till and per-till keys: unchanged (tested).

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| UX M1 | must | Echoed hidden fields could carry a secret into the dialog | Fixed: secret-field check → fallback message; test |
| UX M2 | must | First prompt had no summary, re-prompt did | Fixed as "no summary in either" (parity with #7902); see R3 |
| UX M3 | must | Retry forced innerHTML into any target | Fixed: prompt only for `*-msg` targets (all innerHTML); test row |
| UX M4 | must | No region refresh after success | **Not fixed** — matches today's manager-override path, no data loss; follow-up line on #2731 |
| R1 | minor | Three tests passed for the wrong reason (`HX-Target: x`) | Fixed: valid `-msg` targets, per-till test moved to a real per-till key; each fails with its check removed |
| R2 | minor | Secret deny-list was substring-based (over- and under-blocks) | Fixed: whole-word match + `code/otp/passcode/iban`, `key` only compound; table test |
| R3 | minor | Approver confirms without a summary | Accepted: #7902 parity; follow-up line (carry the handler summary onto the prompt) |
| R4 | minor | Self step-up audit row looks like an override of oneself | Deferred: follow-up line (plain audit when approver == actor) |
| R5 | minor | = UX M4 | Follow-up line |
| R6 | nit | eod sites stepped up with `eod_report`, main till checks `settings` | Fixed: step-up always uses `settings`; test |
| R7 | nit | `sortHidden` reordered repeated values | Fixed: stable sort on name; test |
| R8 | nit | Save-path guard can't see saves through helpers | Follow-up line (with the unwired screens) |
| R9 | nit | Retry drops the query string | Comment added (no wired save reads one) |

Reviewer re-verified by the orchestrator after the fix round: `gofmt -l ./internal` clean, `go test ./internal/pages/ -run 8095` ok.

## Not verified

- No two-till run and no screenshots: the handler path was driven through httptest only. The UX §7 gate asked for 1024×600 / 360 px / RTL / de screenshots; the dialog itself is unchanged from #7902, where they were taken.
- On a phone the dialog still covers the status row (ut-docs#8130, in review); acceptance criterion "status/lock reachable" is only partly met on 360 px until that lands.
