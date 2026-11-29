# Tills & devices landing batch: combined review (ut-docs#7097, #7303, PR #2812)

Date: 2026-11-28. Branch `tills-ux-ghost-7097`, scope `git diff origin/main...HEAD`
(HEAD 0615a508d). One combined independent Reviewer (Fable), read-only: no code
changed, nothing committed by the review.

## What shipped

1. **PR #2812 fixes** (8894af9a6): cloud-remove never targets this till (own till
   id in the merge, own device id refused under any till id); only a
   `till_not_found` 404 counts as "already removed"; the removal PIN is read
   from the POST body only; a revoke of an id not on the roster answers 204 and
   writes no `till_revoked` audit row. Plus a merge of main.
2. **ut-docs#7303** (b2319ed36): `paybroker.ResetRoleStateForTest` and a reset
   (setup + cleanup) in `newFakeBroker`, for the process-wide `roleUnrecorded`.
3. **ut-docs#7097 UX** (0615a508d): Other tills (section and the 10 s
   `/ui/tills/roster` poll) no longer repeats a till that Old entries lists
   (`withoutOldEntries`); an account-only entry with cloud removal OFF says
   "remove it on my.universaltill.com until the next update" with a link button
   (new keys `tills.tree.old.cloud_wait`, `tills.tree.old.cloud_wait_link`,
   English + meta only); help topic `multitill` updated.

## Verification run by the reviewer

- `go build ./...`, `go vet ./internal/pages ./internal/paybroker ./internal/enroll`: clean. `gofmt -l` on the three packages: clean.
- `go test ./internal/pages -run 'Till|Settings|Old|Others|Roster|Ghost'`: ok. `./internal/paybroker`, `./internal/enroll`: ok.
- `go test ./internal/pages -shuffle=22` (whole package, once): **FAIL**, two tests, both deterministic (they fail alone too), both caused by 0615a508d. `TestTapGate_StartFailure...` passes under this seed, so the #7303 reset does what it claims.
- Not done: revert-and-rerun of the TDD claims (review was ordered read-only), full `go test ./...`, guards, a real driven run, real touch hardware.

## Findings

### Blocker

**B1. `TestPersistentShell_NonPageLinksOptOutOfBoost` fails** —
`web/ui/partials/tills_section_old.html:51`. The new link has no
`hx-boost="false"`; the repo's guard test names this exact line. Every other
external link in `web/ui` carries it. The Dev's `-run` filter did not match the
test name, so it was never run. Fix: add `hx-boost="false"`.

**B2. `TestOwnerFourRowCase` fails** — `internal/pages/tills_ghosts_7098_test.go:150-155`.
It still asserts that an account-only entry says "Nothing to do. This does not
affect selling." twice and that neither Other tills nor Old entries contains
"my.universaltill.com". Both are now false by design. The Dev updated
`TestOthersNeverMentionsMyLink` and `TestOldSection_CloudOnlyGhost...` but not
this one (again outside the `-run` filter). The assertion must be rewritten to
the new rule (link allowed in Old entries only, never in Other tills); it is a
recorded owner case, so the rewrite needs the same care as the other two.

The branch cannot merge with the pages package red.

### Important

**I1. The new account link is not gated by `accountlinkoutallowed`** —
`web/ui/partials/tills_section_old.html:50-51`. The same URL in
`web/ui/pages/settings.html:243` is wrapped in `{{ if accountlinkoutallowed }}`
(ADR-0194 §2.3, ut-docs#6401: no account link-out on iOS and on Google Play /
App Store channel builds, because my.universaltill.com leads to checkout).
Scenario: an iPad or a Play-channel till that is the main till, with one
account-only entry and removal off, renders an "Open my.universaltill.com"
button in a store build. That is the pattern the store rule forbids, and the
store submissions are in review. Fix: render the button only when
`accountlinkoutallowed`; decide whether the sentence may still name the site as
plain text there (the claim code precedent keeps text, drops the link) or needs
a store variant like `settings.enrol.claim_help_store`. Add a test with
`buildinfo.OverrideChannelForTest`.

### Medium

**M1. A till that is linked and selling can vanish from Other tills** —
`internal/tills/reconcile.go:176-179` (pre-existing rule) with
`internal/pages/tills_old_entries.go:70`. A local till whose id is in the
account's `removed_tills` becomes `StateOldEntry` with `LongUnseen` forced true
whatever its last-seen time. Before this change it stayed in the roster with
"Linked", its version and queue depth, so the manager could see it was alive.
Now the only place it appears is Old entries, labelled "Old entry" with a
Remove button, and the Other tills banner offers to remove it in one press.
Scenario: the owner removes a till on my.universaltill.com (which the new
wording now tells owners to do) while that device is still on the LAN and
selling; main's page shows no working till, only "old entry, remove".
Suggested: never hide a row whose link is up (or seen inside the stale window)
from the roster, or show the live state on its Old entries row.

**M2. Count heading and banner go stale against the polled roster** —
`web/ui/partials/tills_section_others.html:46` vs `internal/pages/tills_roster.go:207`.
The poll swaps only `#tills-roster`. Until now the number of rows changed only
on enrol/revoke (which fire `tills-changed`); now it also changes when a
local-only till crosses the 24 h unseen line or reconnects. Scenario: shop
closed Sunday, a local-only additional till is hidden on Monday ("0 other
tills"); it boots, the next poll adds its row, the heading still says "0 other
tills" and the banner and Old entries still offer to remove it until the page
is reloaded. The stale Remove existed before; the visible mismatch and the same
till in two lists (the thing this card removes) are new. Suggested: have the
roster response trigger a section refresh when its row set differs, or move the
heading inside the swapped block.

### Low / nit

- **L1.** `web/help/en/multitill.md:24`: sentence break lost: "selling is not affected **Remove old entries** (several at once)..." needs ". " before the bold.
- **L2.** Help says the button arrives "once your shop has switched that on" and, in the same sentence, "until the next update"; the UI string says only "until the next update". The switch is a setting plus a cloud flag, not a version. Wording was owner-requested, so accepted; align the help sentence.
- **L3.** `internal/pages/tills_cloud_remove.go:109` still answers a direct POST with `tills.list.cloud_only.wait` ("Nothing to do..."); its meta description ("Hint for an entry...") is now stale. Key is still used, so no dead key.
- **L4.** `internal/pages/tills_old_entries_test.go:358`: failure message still says "want the entry with 'Nothing to do'".
- **L5.** Roster poll now runs `tillsOthersView` every 10 s: a second `ListTills`, the merge, `registerSupersedes` and several settings reads per poll. Bounded (one row per till), no fetch; fine at shop scale, worth one shared `ListTills` later.
- **L6.** After a process restart with the page left open the fleet cache is empty, so the poll shows the hidden rows again until a reload. Fails open (shows more, hides nothing); acceptable.
- **L7.** RTL: the host name sits inside a translatable sentence with no `<bdi>`; the trailing full stop may jump sides in fa/ar. Button uses `btn secondary`, other link-out buttons use `btn btn-touch`. Emulated viewport only (Dev note); no RTL or long-locale screenshot was taken.

### Checked, no finding

- Link security: `rel="noopener"`, static https URL, no query string, no PIN, device id or till id in it. Referrer is origin-only by browser default; matches the existing link-outs.
- PIN from body only: `tills-tree.js:157` and the inline panel send `override_pin` in the POST body; `device_id` stays in the query (not a secret) and is still read from `r.Form`.
- Self-target guard: both the merge (`IsSelf`) and the own-device-id check hold; an empty own device id cannot match because an empty `device_id` is never `listed`.
- `RemoveFromAccount`: only `till_not_found` is success; `not_enabled` still maps to `ErrRemoveNotEnabled`; tests cover empty body, plain 404 page and `store not found`.
- Revoke audit: the existence check runs after the primary-only refusal and the PIN check, so it leaks nothing to an unauthenticated caller; a lookup error falls through to the old path.
- Hiding logic: account-only rows never had a roster row, so only local long-unseen rows are removed; they are always removable, so the banner always shows when something is hidden. Account unreadable: `StateLocalOnly` is never set, nothing is hidden, on both the page and the poll (the page needs no `CloudOK` guard). A just-joined till is never hidden.
- Flag ON: template branch and `Removable` logic untouched; `TestOldSection_CloudOnlyGhostIsRemovableWithThePinWhenSwitchedOn` green.
- #7303 completeness: `roleUnrecorded` is the only mutable process-wide state `paybroker` adds besides the resolver/client seams; every pages test that makes a broker refuse goes through `newFakeBroker`. The pages fleet cache is reset by `stubFleet`'s cleanup.
- i18n: both new keys in `en.json` and `en.meta.json` (description + review), English only (ADR-0160). No real shop names, no secrets, no new file writes or cwd-relative paths in the diff.
- That an owner can remove a till on my.universaltill.com: an endpoint exists in ut-cloud (`internal/api/app_endpoints_remove_till.go`); the my. screen itself was not opened.

## Verdict

**Changes requested. Not mergeable as is.** B1 and B2 turn the pages package
red; I1 should be fixed in the same pass (store builds). M1 and M2 need a
decision: fix here or a follow-up card each. Parts (1) and (2) of the batch are
sound on their own.

## Deferred

- M1, M2 if not fixed in this branch: one card each.
- Pre-existing wart from the Dev notes: "0 other tills" above the row of this till.

Pre-flight: help topic updated (L1/L2 open); docs-shots manifest regenerated by Dev (not re-run); en.json + meta only; no migration, no ADR, no README change needed; tests named in B2/L4 and the store-channel gate (I1) still to change; full suite and guards not run by the reviewer.
