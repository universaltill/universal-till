# Review — operator proof on /api/sync/settings/apply (ut-docs#7905)

- **Card:** universaltill/ut-docs#7905 (security, complexity:hard), part of epic ut-docs#2731
- **Decision:** ADR-0115 §1 amendment 2026-12-11 (ut-docs branch `docs/7905-settings-apply-proof`)
- **Built by:** Sonnet (Dev). **Design:** Opus (Architect). **Reviewed by:** Fable (independent, different model). **Tested by:** separate Tester agent.

## What shipped
- Main till: `POST /api/sync/settings/apply` takes `actor_pin`. With the new
  shop-wide dark switch `settings.apply_elevation_required` on, the PIN of the
  holder (approver if set, else actor) is checked over pinned TLS with the same
  `checkOperatorProof` and the same per-till `userApplyProofLimiter` as
  `/api/sync/users/apply`. Order: `tls_required` → `operator_proof_required` →
  `operator_proof_locked` (429, before PBKDF2) → `operator_proof_invalid`, then
  today's permission checks. Fiscal checks on the actor pass only when the
  actor is the proven user. The switch key itself is refused from a paired
  till (`409 main_till_only`). Switch off: `actor_pin` is never read.
- Audit: `settings_apply_proof_refused` (key names, capped; never values or
  the PIN) and `settings_apply_proof_locked_out`. `writeProofRefusal` shared
  with users/apply.
- Additional till: `elevationCheck.ProofPIN` (`proofSecret`, redacted in fmt
  and JSON) carries the approver's `override_pin` from an elevated check only;
  `applySettingsOnMain` sends it only over pinned TLS (`WithTLSRequired`) and
  maps the four refusal codes to new English keys
  `settings.error.main_till_{proof_required,proof_invalid,proof_locked,tls_required}`.
- No migration (absent row = off), no cloud mirror file changed.

## Findings (Fable)
| # | Sev | Finding | Outcome |
|---|---|---|---|
| L1 | low | `in.ActorPIN` stayed in the request struct after the proof | **fixed** — cleared right after the proof block |
| L2 | low | a switch read error counts as off (fails open) | **accepted** — same rule as the users switch (ADR decision 1); recorded as an ADR residual |
| L3 | low | an updated replica sends the approver PIN over pinned TLS even when the main switch is off | **accepted** — ADR-0115 2026-12-04 decision 3; recorded as an ADR residual |
| L4 | low | refused-proof audit row stored uncapped caller key names | **fixed** — ≤32 names, each ≤64 bytes |
| L5 | low | a bearer thief can keep its till locked out, blocking honest elevated saves | **accepted** — availability only; added to the ADR residuals |
| N1 | nit | `actorProven` compared raw request ids | **fixed** — `holder.ID == actor.ID` |
| N2 | nit | 429 + Retry-After reaches the operator as 409, "a few minutes" wording | **accepted** — same text and mapping as the users keys (#7416) |
| N3 | nit | new keys not in key order in en.json/en.meta.json | **accepted** — guards pass; no ordering rule |
| N4 | nit | no test for approver == actor on a fiscal key | **fixed** — Tester's `sync_settings_proof_selfapproved_7905_test.go` |

## Extra verification
- TDD re-verified by the orchestrator in a separate worktree: with the proof
  call disabled, 9 `_7905` tests fail; restored, all pass. Fable re-verified 4
  further reverts, each failing its own test.
- Tester: 24 single mutations, 23 caught by Dev's tests; the survivor
  (`ApproverID == ActorID` dropped) is now caught by the ported test. Switch-off
  wrong-PIN-over-TLS test added (no guess counted, no audit row).
- `go test -race ./internal/pages/ -run '7905|7416|7417|SyncSettings|Settings'`,
  `go test ./internal/data/...`, `go vet`, gofmt, golangci-lint (pages, data)
  and the guards data-access, i18n, i18n-meta, fixed-dates, no-showmodal,
  no-native-confirm, core-neutral, help-topics, kiosk-engine,
  compliance-claims, mail-addresses, rtl-logical-css, cloud-mirror-link pass.
- No screenshots: no template/CSS/JS changed and the switch has no UI.

Pre-flight: help topic n/a (dark switch, no UI or Settings toggle); `reference/` n/a (no till reference page covers this endpoint; ut-docs `architecture/lan-sync.md` and `architecture/pos-auth.md` updated); README n/a; en.json keys → en.meta.json updated; amended ADR → `adr/README.md` index unchanged (title unchanged, guard-adr-index ok); cloud mirror n/a; follow-up work → new Backlog card (settings PIN step-up on additional tills).

## CI follow-ups (after review)
- `guard-docs-shots`: no rendered pixel changes; surface record refreshed (`Docs-Shots-Unchanged: true`).
- `guard-deadcode-baseline`: `proofSecret`'s `String`/`GoString`/`MarshalJSON` were reachable only through fmt/json reflection. Redesigned without those methods: `ProofPIN *proofSecret` (unexported field; formatting the check prints an address, JSON prints `{}`), read with `reveal()`. The redaction test still formats the whole check in `%v`/`%+v`/`%#v` and JSON.

## Verdict
Approved by Fable after the fixes above. Deferred: the PIN step-up for
session-allowed Settings saves on an additional till (new card), the Settings
toggle for the switch (ut-docs#7903), and the offline-cracking residual
(ut-docs#7904).
