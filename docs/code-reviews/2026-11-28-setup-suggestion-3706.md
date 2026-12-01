# Review: setup wizard shop-type suggestion (ut-docs#3706, 2026-11-28)

Part of the plugins-wire2 combined review; the full record is
`docs/code-reviews/2026-11-28-plugins-wire2.md` (lands with universal-till
#2808). Reviewer: Fable (code built by a Sonnet agent).

## What shipped
An optional, never pre-ticked plugin suggestion on the wizard's shop-type
step, driven only by the catalogue's signed `shop_types` field (#7246).

## Findings
| Sev | Finding | Result |
|---|---|---|
| important (security) | the pick was "highest semver among listings naming the type": the type and the version are the publisher's own words, so any publisher could become the first-run suggestion of every new shop of a type, installed by one tick without the plugin store's consent step for an unverified plugin | fixed: only `official` or `verified` listings (marketplace tier, never the id prefix), official first, then semver. `TestShopTypeSuggestionFor_NeverSuggestsAnUnverifiedListing` failed before the fix |
| nit | comment claimed a failed ticked install leaves no trace; the shared install path records a failed status | comment corrected |

## Checked and clean
Posted listing id is matched against the catalogue's suggestion for the
posted, known shop type; paid and `tax` listings excluded; the install goes
through the normal verified install path (signature, compatibility,
permissions ungranted); nothing installs without the tick; core names no
plugin (guard-core-neutral passes).

## Accepted
The GET may wait up to 3 s once per 30 s for the catalogue when offline (the
tax catalogue's budget). Wizard checkbox not driven in a browser.

Pre-flight: help topic `choose-shop-type.md` updated by the PR; `en.json`
keys have `en.meta.json` entries; docs-shots deferred to the one run after
the last till merge; contract `reference/contracts/plugin-shop-types.md`
gains the trust rule (ut-docs #7278).

## Verdict
Approve after the fix. Merge after #2809; retarget to main.
