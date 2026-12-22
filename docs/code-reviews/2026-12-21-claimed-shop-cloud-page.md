# Review: a shop with an owner is not offered the claim/trial page; Settings paths in messages are real

Date: 2026-12-21. Branch `fix/tablet-trial-claimed-cloud-page`. Reviewer: independent Fable subagent (reviewer role), findings triaged below.

## Problem (live, owner's tablet, v0.44.2)

The tablet's shop already had an owner in the cloud (plan Local, no subscription). The till still showed
"Keep your shop safe in the cloud" with an email box and **Start free trial**. The button asks the cloud to
mail a claim link; the cloud answers 409 `already_claimed` for any shop with an owner (before it looks at the
address), and the till said "See your plan under Settings > Subscription", a place the Settings sidebar no
longer has (merged into Tills & devices > Shop and sync by ut-docs#7173).

## Change

- `GET /cloud` sends a shop the cloud says has an owner (`entitlement.KeyStoreClaimed`) to its plan
  (`/settings#subscription`, inside Shop and sync), as it already did for a paid plan
  (`cloudPageGoesToPlan`). A joined till keeps its "the main till connects the shop" note.
- The Menu's cloud tile for such a shop reads "Your plan: <plan>" / "See your plan" (store builds: "Plan
  details") and opens the plan card. A free shop reads Local; a lapsed or unconfirmed paid plan keeps its name.
- A 409 from the claim-by-email route stores `claimed=true`, so the next open goes to the plan.
- The 409 sentence is a new key, `cloud.connect.email_already_claimed_plan`, naming
  Settings → Tills & devices → Shop and sync → Your plan (old translations named the wrong place, so the
  old key is dropped rather than its English changed).
- Eight other English strings named Settings places that do not exist (Settings → Printer, → Tills,
  → Device profile, → Tills → Show pairing code); they now name the real path. Help: start-your-cloud,
  multitill.
- `TestMessages_SettingsMenuPathsNameRealSidebarEntries` pins every "Settings > X" path in en.json to the
  real sidebar (first step a category or section, a category followed by one of its own sections, whole-name
  match); `TestSettingsSidebarProblems_FindsMadeUpPaths` proves the checker reports made-up paths.

## TDD

Red first: the claimed-shop page and tile tests, the 409 sentence and the path test failed on main
(the path test listed the nine wrong strings); green after the change.

## Findings and triage

| # | Finding | Decision |
|---|---------|----------|
| M1 | 409 text and help promised "a free trial" on store builds, where the plan card has no button | Fixed: neutral wording, no trial claim |
| M2 | Tile called a lapsed/stale paid plan "Local (free)" while the card says "Shop · ended" | Fixed: Local only for a free shop; test for lapsed and stale |
| M3 | Path test matched prefixes ("Displays"), skipped a missing label, had no self-test | Fixed: whole-name match, missing label fails, self-test added; steps inside a card stay unchecked (stated in the test) |
| L1 | A 409 taught the till nothing | Fixed: 409 stores `claimed=true`; test |
| L2 | Joined till with relayed claimed=true lost its note | Fixed: `cloudPageGoesToPlan` keeps it; table test |
| L3 | Stale claimed=true after release, offline | Accepted: the page waits up to 2 s for a check-in, which overwrites the flag; offline the owner lands in Shop and sync, which has "Reconnect this till to a shop" |
| L5 | iOS tile test scanned the whole menu for "trial" | Fixed: scoped to the tile |
| L6 | Stale meta / help next to edited strings | Fixed meta of `tills.join_error.cloud_code`, multitill Device profile path; "Show pairing code" wording elsewhere in help left for a help pass |
| L7 | Comments still said "Shop and sync > Subscription" | Fixed |
| new | `TestPostPrintLabels_SystemModeRendersPosNoticeError` compared raw text with HTML ("&" → "&amp;") | Fixed: compares the escaped text |

## Gate

gofmt, go build, go vet, golangci-lint (0 issues), i18n, i18n-meta, help-*, fixed-dates, compliance, competitor,
mail, rtl, core-neutral, store-strings, private-repo-links guards; full `go test ./... -timeout 40m`.
