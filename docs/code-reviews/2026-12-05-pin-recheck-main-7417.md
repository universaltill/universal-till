# Review — main till re-checks PIN uniqueness from a sealed PIN (ut-docs#7417)

- **Date:** 2026-12-05
- **Branch:** `feat/7417-pin-recheck-main` (+ ut-docs `docs/7417-pin-recheck-main`)
- **Author:** Dev subagent (Sonnet); **Architect:** Opus; **Tester:** separate subagent;
  **Reviewer:** Fable (round 1, security card), fix verification by Opus. Each a different
  model from the author.
- **Complexity:** hard, security.

## What shipped (dark)

ADR-0115 §1's accepted residual: two admins on two tills could set the same PIN for different
users inside one pull interval. Behind the shop-wide setting `users.apply_pin_recheck`
(default off; settable on the main till only):

- `hpke.Seal` (random ephemeral) next to `SealDeterministic`; `directivekey` gains `Shared`,
  `ParsePublic`, `SealTo`, the LAN info string `universaltill/till-user-pin-lan/v1` and AAD
  `till_id\nop\nuser_id`, so a LAN seal never opens as a cloud seal or for another till/user/op.
- `GET /api/sync/directive-key` on the main till: sync bearer, pinned TLS only, creates the key
  on first ask (a main never linked to the cloud gets one); a replica answers 409.
- The additional till seals the new PIN to that key and sends `pin_sealed` next to `pin_hash`
  on `set_pin`; an old main (404) or a missing key falls back to today's hash-only apply.
- The main till takes the till id from the bearer, refuses `pin_sealed` without TLS (403),
  opens it, checks it matches `pin_hash`, and checks uniqueness against every other active
  user outside the write transaction, under one PIN-write lock shared by the four main-till
  PIN paths (sync apply, users page, own PIN change, cloud directive). A clash is
  `409 pin_taken` → existing `users.error.pin_taken`.
- The lock is a 1-slot, ctx-aware lock: 10 s wait, then `503 pin_write_busy` (Retry-After) or
  a transient directive error; released by `defer`.

## Review

Fable round 1 (`ut-docs temp/7417-pin-recheck/review-r1.md`): no High. Crypto, bearer-bound
till id, secrecy and the switch-off apply path judged sound.

| id | finding | outcome |
|---|---|---|
| M1 | lock released by hand; a panic leaves it held | fixed: `defer`, once-guarded; panic tests |
| M2 | one paired till can hold the lock and stall PIN writes | fixed: bounded ctx wait → 503; residual in the ADR |
| L1 | "switch off = byte-for-byte" untrue | fixed: ADR wording |
| L2 | users page holds the lock across revoke/audit/response | fixed |
| L3 | own PIN change waits while holding a lockout slot | fixed: lock first |
| L8 | `pin_sealed` accepted without TLS | fixed: 403 `tls_required` |
| L10 | ADR should say the public key reaches every paired till | fixed |
| L4 | `create` with `pin_hash` and reactivation bypass lock/re-check | follow-up (card comment) |
| L5 | hash-only fallback logged once; audit doesn't say "not re-checked" | follow-up |
| L6 | `sync.till_id` ≠ bearer till id fails as "unreachable" with no diagnostic | follow-up |
| L7 | no negative cache of a failed key fetch; fetch under the cache mutex | follow-up |
| L9 | test gaps (cloud directive lock, 409 counting, 150 ms timing) | follow-up |

Fix verification (Opus, scoped to commit 209e3647; `review-r1.md`, "Round 1 fix
verification"): M1, L1, L2, L3, L8 closed; M2 closed on the apply path and users page. New:

| id | finding | outcome |
|---|---|---|
| N1 | a cloud PIN directive hitting a busy lock was mapped to `failed` (dropped for good) | fixed: `cloudsync.ErrUserDirectiveRetry` → `statusRetry`; tests `TestApplyUserDirective_BusyIsRetryNotFailed`, `TestCloudUserDirective_LockBusy_IsRetrySentinel` |
| N2 | own-PIN change's deferred unlock also covers session revoke and current-PIN check | follow-up (low) |
| N3 | users page 503 text hardcoded English | fixed: `users.error.pin_write_busy` + meta |

N1's fix was checked by the orchestrator (Opus, not its author): a two-line sentinel wrap and
an `errors.Is` mapping in `cloudsync.apply`; its test fails without it.

Tester (`tester.md`): PASS. 11 deliberate breaks each turned a named test red; one test
defect fixed (a failing lock test left the process-wide lock held → package deadlock).
VerifyPIN ≈ 15 ms/user here; a Pi 4 needs measuring (30 s sealed timeout ≈ 200–500 users).
No real two-till run: there is no pairing harness; in-process tests over real TLS with two
databases cover it. A real paired run on Pis is required before the switch goes on for any
shop.

Pre-flight: ADR-0115 amended (index guard ok) + `reference/till-user-directives.md` §9 +
`architecture/lan-sync.md` updated; help n/a (dark, no UI); `en.json`: one new key `users.error.pin_write_busy` →
`en.meta.json`; reuses `users.error.pin_taken`; settings registry n/a (shop-wide setting, no registry
entry per the brief); docs-shots surface hash refreshed (no pixel change); CHANGELOG updated.
