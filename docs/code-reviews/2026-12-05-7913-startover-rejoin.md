# Code review 2026-12-05: Rejoin / Start over / dead-till removal / one main per shop (ut-docs#7913, ADR-0247)

Reviewer: combined independent Reviewer (not the Dev, not the Tester). Branch `fast-1205-startover-7913`, uncommitted worktrees ut-cloud, universal-till, ut-my-shop, ut-docs. Same record in each repo.

Pre-flight: reviewed by reading the full diff of the files below; targeted `go test -run 'StaleMain|SingleMain|Rejoin|StartOver|RemoveDead'` in ut-cloud/internal/merchantauth green after the fix; `go vet` clean; full suites not re-run (a final run follows).

## Scope read
ut-cloud: merchantauth/{single_main,rejoin_code,start_over,remove_dead,stale_main,replace_code,confirm_main,replace_till,pairing_codes}.go, httpapi/handlers/stores_pair.go, api/app_endpoints{,_rejoin_till,_start_over,_remove_dead,_choose_main}.go, app_store_access.go.
universal-till: internal/enroll/pair.go, pages/settings_page.go (+ setup_cloud_pair.go read lightly).
ut-my-shop: only skimmed through the API contract; React components were NOT line-reviewed (tester drove vitest only).

## Findings
1. [MEDIUM, confirmed, FIXED] ut-cloud `merchantauth/stale_main.go` staleMainCandidates: with no designation among the listed rows and two or more stale main-role rows, every one counted as a "duplicate" of the other, so the sweep retired ALL main rows (non-final, but then Rejoin/Start over find nothing to offer: both skip tombstoned rows, leaving the owner with no recovery path from my.). Fix: when every main row is a candidate and no designated holder is listed, the most recently seen one is kept. Test `TestStaleMainKeepsOneMainWhenNoneIsDesignated` (fails with n=2 without the fix, passes with it).
2. [LOW, accepted, per ADR-0247 s6a] `retireOtherMainsInTx` (confirm-main, replace, choose-main, rejoin, replace-code redeem) retires other main-role rows even when one was seen recently; ConfirmDesignatedMain has no liveness guard on those rows. Retirement is non-final and the till heals through recover, but a live non-designated main till stops syncing until it heals and may re-create the two-main state (the repair prompt then shows). Matches the owner decision; keep it visible in the ADR consequences.
3. [LOW, accepted] StartOver retire set and its hash cover only fleet rows; a live credential with no fleet row is not retired, but the redeem re-check (`checkStartOverRedeem`) refuses while it was used within 15 minutes. An offline credential-only row survives and stays as a live credential of an unlisted device; harmless to the new main.
4. [INFO] Start over redeem does not call retireOtherMainsInTx (only the replace branch does). Safe now because the mint tombstones every listed till; a till added between mint and redeem that is offline would remain a second main row only if it reports main role; the manage main_conflict repair state covers it.

## Verified OK (evidence by reading)
- Owner-only: every new /ui/app route has an owner row in appStoreAccessTable, calls appOwnedStore (store taken from the session-owned store, never from the body) then requireStepUp; the GET preview needs step-up too. Device ids come from the path/body and are always resolved inside that one store (queries carry MerchantIDEQ / tenantscope), so no cross-store IDOR.
- Codes: minted hashed through the shared mintPairingCodeInTx; plaintext returned once; audit payloads carry device_id/purpose only; handler logs ids only. Redeem is single-use: store lock + re-read + conditional UPDATE on redeemed_at IS NULL (n==0 -> invalid), per-code rate slot spent on every 409 that leaves the code usable. Flag off -> code answers as invalid_code, routes 404 not_enabled; defaults false (STALE_MAIN_SWEEP dry-run default true).
- Takeover: confirm must equal the code's target; target re-validated under the lock (listed, un-tombstoned, main role, silent 15 min incl. link socket); new key required and pinned, old rows no longer newest key carrier; designation kept or taken, a live other holder blocks (rejoin_role_conflict), a dead one released; release_old proven by the install's bearer token matched by hash against a live credential of the same store, retired final; the till now sends that bearer (enroll/pair.go:144,687; tester failure 1 fixed).
- Tx discipline: all queries inside withTx use tx / tx.Client() (lastSeenOfClient, tombstonedDevices(tx.Client())); link_version bumps come from ReleaseMainTill / designateMainTillInTx / revokeInTx.
- Bulk remove: per-till transaction through the single-remove rule with a 24 h threshold, designated/primary tills skipped, max 100, body 32 KiB, strict JSON.
- ResolveMainConflict idempotent and requires a live credential on the kept till and a main row.
- Till Settings path: `confirm_rejoin` only with a device id, elevation prompt carries the fields, replica refused before sending, no loop on a repeated confirm.

## Residual risks / not covered
- ut-my-shop React components and i18n strings (rejoinStrings.ts) not line-reviewed here; tester covered them by vitest only, no browser run of my.; dark/RTL/360px unchecked.
- Concurrent redeem test is SQLite only; no Postgres variant.
- Cross-repo name pin test against universal-till source still to add after merge.
- Flag flips (TILL_REJOIN_CODE_ENABLED, TILL_START_OVER_ENABLED, STALE_MAIN_SWEEP_ENABLED) are an owner decision after all three repos merge; run the sweep dry-run first.

## Verdict
Approve with finding 1 fixed (ut-cloud/internal/merchantauth/stale_main.go, stale_main_test.go).
