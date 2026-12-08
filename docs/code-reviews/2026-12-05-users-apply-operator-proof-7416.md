# Review — operator proof on `POST /api/sync/users/apply` (ut-docs#7416)

- **Date:** 2026-12-05
- **Branch / PR:** `fix/7416-users-apply-operator-proof` → universaltill/universal-till#2920
- **Docs:** ADR-0115 §1 amendment, universaltill/ut-docs#7897
- **Built by:** Sonnet (Dev, earlier cycle; review fixes and test hardening this cycle)
- **Reviewed by:** Fable, two rounds (hard, security). The reviewer model differs from the author's.

Pre-flight: help topic n/a (the switch is dark and has no Settings screen; the toggle, its help text and the registry entry are deferred to follow-up B, tracked on epic #2731); docs-shots n/a (no rendered change, surface record refreshed); `en.json` keys → `en.meta.json` updated (4 keys, English only); amended ADR → ADR-0115 updated in ut-docs#7897, with the `pos-auth`/`lan-sync` one-liners; settings registry / ut-cloud re-pin n/a (key not in `AgentSettings`); README n/a; follow-ups → epic #2731 checklist + Backlog cards (see the close-out on ut-docs#7416).

## What shipped

Behind the till setting `users.apply_elevation_required` (default off, read per request):

- **Main till:** checks the acting operator's PIN (`actor_pin`) against its own `users` row with `auth.VerifyPIN`. It does this only over pinned LAN TLS. The refusals are checked in this order: `tls_required`, then `operator_proof_required`, then `operator_proof_locked` (429), then `operator_proof_invalid`. The `system` and `kiosk` actors are refused. `ensure_payee` is not gated.
- **Per-paired-till proof limiter:** 5 failures in 10 minutes lock that till's proofs. The lock starts at 30 s and doubles each time up to 15 min. It never touches the device's login lockout.
- **Additional till:** attaches `actor_pin` (the approver's `override_pin`, or the staffer's `current_pin`) only when it holds the main till's pin. The request carries a `lantls.WithTLSRequired` marker, so it can never fall back to plain HTTP.
- **Switch off:** the main till behaves exactly as before.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| H1 | High | `users.apply_elevation_required` is a shop-wide key, and `/api/sync/settings/apply` accepted it from any paired till with a trusted `actor_id`. A stolen bearer could switch the proof off, then use users/apply with no PIN. | **Fixed.** `sync_settings.go` refuses the key from a paired till with `409 main_till_only`, the same as the shop type. The key stays shop-wide so the bundle still carries it to replicas. Test: `TestSyncSettingsApply_RefusesUserApplyProofKey_7416` covers the flag, a mixed batch and an ordinary key; a mutation proved it guards the fix. Round 2 also checked every other path that writes settings (other `/api/sync/*` writers, the reverse bundle, the cloud `set_till_setting` directive, plugins, key aliases and case variants): none can reach this key. |
| L1 | Low | Guessing just under the lock threshold (4 per 10 min, about 576 a day) never triggers a lock. | **Accepted, documented.** Offline cracking of the bundle's `pin_hash` is faster; ADR §6 residuals now state the rate. |
| L2 | Low | The refusal audit stored a caller-supplied `user_id` of up to about 16 KB as its entity. | **Fixed.** The id is used only if it is at most 64 bytes; otherwise the entry falls back to `actor.ID`. Test: `TestSyncUsersProof_RefusalAuditEntityIsBounded_7416`. |
| L3 | Low | `current_pin` is sent even when the main till has the switch off. | **Accepted.** This is deliberate (ADR §4) and happens only over pinned TLS. No body logging exists on either side. |
| N1 (r1) | Nit | A timing difference between "unprovable actor" and "wrong PIN" | **Accepted.** It leaks nothing the bundle doesn't already give. |
| N2 (r1) | Nit | Uncounted refusals are logged with no throttle. | **Accepted.** This matches the existing `forbidden` path. |
| N3 (r1) | Nit | The ADR listed the refusal order differently from the code. | **Fixed** in the ADR. |
| N4 (r1) | Nit | Limiter buckets for revoked tills are never removed. | **Accepted.** The map is bounded by the number of tills ever paired. |
| N1 (r2) | Nit | The lockout/login test comment overstated what it guards. | **Fixed** (the comment now says what it catches). |
| N2 (r2) | Nit | The ADR said "own surfaces" although there is no Settings screen yet. | **Fixed** in the ADR. |

Tester gaps G1–G4 from the earlier cycle are closed, each proven by a mutation:

- **G1:** a table-driven test shows elevated create, set_pin, set_active and set_role each send `actor_pin` over TLS.
- **G2:** the test asserts the exact lockout schedule.
- **G3:** the `tls_required` mapping is tested through the real transport, and zero requests reach the main till.
- **G4:** the login check goes through the handler's own `AuthSvc`.

## Verification

- `gofmt`, `go vet`, `golangci-lint` (0 issues), `go build ./...`.
- `go test -race -run 7416` passed on pages, lantls and data.
- `go test -race -count=8` passed on the two new tests. A single failure seen earlier happened while another agent was mutating `sync_users_proof.go` at the same time, so it was cross-agent interference, not a flake.
- Full `go test ./...`.
- CI guards: all pass locally except four that this container cannot run: armv7 seccomp (no qemu-arm), catimport version (tags not fetched), deadcode (the tool binary was built with an older Go), and the shellcheck version check (no shellcheck). CI runs those four.
- The driven two-till run from the earlier Tester phase still stands. This cycle changed only the settings-apply refusal and the audit entity.

## Verdict

Approve. Round 1 asked for changes (H1); round 2, scoped to the fixes, approved them.

## Deferred

These follow-ups come from the Architect brief §9 (A–F) and the round-1 residual. They are tracked on epic #2731 and as Backlog cards:

- **A:** a PIN step-up on additional tills, plus a PIN prompt for promote-to-super-admin.
- **B:** a Settings toggle showing "N of M tills sent a proof", the registry entry and the ut-cloud re-pin.
- **C:** refuse `system`/`kiosk` whether or not the switch is on.
- **D:** an operator secret that is not in the bundle (needs an ADR).
- **E and F (optional).**
- Give settings/apply the same operator proof.
