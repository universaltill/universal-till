# Review: independent verification of the Tills & devices removals (PR #2790, PR #2786)

Reviewer: Fable 5.2, independent of the Dev agent and of the first review
(`2026-11-28-tills-tree.md`, read but not trusted). Scope: the merged diffs
`3a5199a80^1..3a5199a80` (#2790, one tree + PIN panel) and #2786 (`bb58daf1f`, ghost removal:
`authorizeTillRemoval`, revoke / revoke-stale / cloud-remove / verify-pin, register retire and
auto-retire, `enroll.RemoveFromAccount`). Adversarial, server side only; every suspected hole got a Go
reproduction that failed before its fix.

Pre-flight: `gofmt -l` clean, `go build ./...`, `go vet` and full `go test` of `internal/pages`,
`internal/enroll`, `internal/tills` green; `guard-fixed-dates`, `guard-data-access` green. No locale,
template, migration or help change, so the i18n / help / showModal guards are untouched by this branch. Not
run: the rest of `go test ./...`, golangci-lint, e2e.

## Findings (all fixed here)

1. **Medium, fixed: cloud-remove could target the till you are on.** `tills_cloud_remove.go` merged the
   account list with an empty `Self.ID`. The main till has no row in its own roster, so its own account entry
   came out as `cloud_only` with a Remove action: a POST naming the main till's device id (with a manager PIN)
   passed the "must be a listed account-only entry" check and was sent to the cloud. The page never offered
   it (the page's merge does know the till's id); a direct POST did. The cloud refuses a self-removal
   (`cannot_remove_self`), so this was a missing layer on the till, not a live removal. Fix: the handler
   passes `discovery.ReportedTillID` into the merge, skips `IsSelf`, and refuses the till's own cloud device
   id (`enroll.Effective(cfg).Marketplace.DeviceID`) under any till id (a stale till id for the same
   device). Tests: `TestCloudRemoveNeverTargetsThisTill`,
   `TestCloudRemoveNeverTargetsOwnDeviceIDUnderAnotherTillID` (both 204 + 1 cloud call before, 409 + 0 after).
2. **Medium, fixed: any 404 from the cloud was reported and audited as a removal.**
   `enroll.RemoveFromAccount` treated every 404 without `not_enabled` in the body as "already gone". The
   cloud also answers 404 for `store not found`, and a proxy or a cloud build without the route answers a
   bare 404: the till then showed success and wrote `till_cloud_removed` for an entry that is still there.
   Fix: only the cloud's `till_not_found` is success; every other 404 is an error ("nothing was changed").
   Test: `TestRemoveFromAccount` (empty body, plain text, `not_found`).
3. **Low, fixed: the manager PIN was accepted from the query string.** `authorizeTillRemoval` read
   `r.Form`, which includes the URL. The panel posts the PIN in the body, but a caller could put it in the
   URL, where access logs, proxies and history keep it. Fix: `r.PostForm` only. Test:
   `TestRemovalPINNotAcceptedFromTheURL`.
4. **Low, fixed: a removal that did not happen was audited.** `POST /api/sync/tills/{id}/revoke` wrote
   `till_revoked` for any id, so a double press or an invented id produced audit rows for tills that were
   never removed. Fix: an id not on the roster answers the same 204 (the button stays idempotent) and writes
   nothing. Test: `TestRevokeAuditsOnlyARealRemoval` (3 rows before, 1 after).

## Checked, no finding

- **PIN enforced server side on every removal route.** revoke, revoke-stale, cloud-remove and verify-pin all
  call `authorizeTillRemoval`; none is in the auth middleware's exempt list, so a session is needed as well.
  A manager session alone is refused (403); a cashier needs a manager's PIN; a cashier's own PIN counts as a
  failure (`AuthorizeManager`). The audit actor is the PIN's manager. The PIN is never logged or put in an
  audit payload.
- **Brute force.** Every check goes through `auth.Service.checkPIN`: one device-wide limiter shared with the
  keypad, escalating 30 s to 15 min, not reset by a success. verify-pin is not a separate oracle. Replica and
  flag-off refusals run before the PIN, so they burn no attempts. PIN hashes are PBKDF2, compared with `subtle.ConstantTimeCompare` in
  `VerifyPIN`.
- **CSRF.** No token anywhere in this product; the session cookie is `SameSite=Lax`, so a cross-site POST
  carries no session, and these routes also need the PIN in the body. Same posture as every other
  state-changing route; not changed here.
- **Main till / this till on the local routes.** The roster holds only other tills; revoke-stale passes the
  till's id and skips `IsSelf`; `RetireRegister` refuses this till's own register, the last active one, an
  open shift and unsent sales, whoever calls it.
- **No sales or fiscal data lost.** `DeleteTill` deletes one `tills` row; the only cascade is
  `till_tls_pinned`. Registers are soft-disabled (`is_active = 0`), never deleted; sales, shifts and
  no-sale rows are not touched.
- **Idempotency / races.** Revoke retires the register first and re-activates it if the delete fails; a
  second press is a no-op. Cloud remove never queues or retries.
- **Auto-retire.** Default off (`TestAutoRetireDefaultOff`); `maybeAutoRetireRegisters` returns before any
  read when the flag is off, on a replica, or without a fresh account list; at most one run a day; same
  guards as a manual retire; audited as `system`. Its switch is manager + main till only.
- **Cloud client.** Device id travels in a JSON body, never in the URL; store id is query-escaped on the
  read; the bearer is only in the `Authorization` header and no error string carries it; default TLS
  verification (the pinned transport only handles the main-till host); 5 s timeout; body reads are bounded.

## Not fixed (for the backlog)

- An account-only entry whose device id belongs to **another live till** (not this one) is still accepted by
  the till; only the cloud's "seen in the last 15 minutes" rule stops it. A till-side refusal needs a decision
  on what "same device" entries the page should offer, so it is left for a card.
- revoke retire + delete is two transactions with a compensating re-activate, not one. Accepted as is.

## Verdict

Approve with the four fixes above. Nothing here blocks the flags staying off; fix 1 and 2 should land before
`tills.cloud_remove_enabled` is switched on for any shop.
