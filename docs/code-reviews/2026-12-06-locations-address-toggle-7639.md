# Review: Settings toggle for the stock-location address (ut-docs#7639)

Date: 2026-12-06 · Lane: `lane:cloud-41` · Branch: `feat/7639-locations-address-toggle`
Author model: Sonnet 5.5 (Dev) · Reviewer model: Opus 5.5 (independent subagent, fresh context)

## What shipped

- **Settings → Stock** gets a second checkbox, "Record a street address for each location",
  inside the existing `#settings-stock-tracking` card. It is shop-wide: the card's existing
  lock region greys it out on an additional till, and `saveShopSettings` writes it through to
  the main till because `locations.address_enabled` is in `ShopWideSettingPrefixes`.
- `POST /api/settings/locations-address` is cloned from the `catalog-pre-pack-unit-price`
  handler. It is manager-gated through `checkOrElevate` with an elevation prompt, stores
  exactly `"true"`/`"false"` (the Locations reader treats only `"true"` as on), and audits
  `locations_address_changed`.
- `data.LocationsAddressEnabledKey` const, used by `locations_page.go` and the handler.
- Registry entry in `internal/data/agent_settings.go`: tier `never`, not remote-writable.
  `docs/till-settings-registry.json` and `docs/shop-template-classes.json` are regenerated,
  and the ut-cloud byte-identical copy is re-pinned in a paired PR.
- New `en.json` keys: `settings.locations_address.label`/`.hint` and
  `elevation.summary.locations_address_on`/`_off`. Each has `en.meta.json` metadata, and
  the text is English only (ADR-0160).
- Help: step 6 under "Stock locations" in `web/help/en/inventory.md` covers the Street,
  Postcode and City fields, what turning the switch off does, that it is shop-wide, and the
  German premises-address use. It makes no certification claim (ADR-0040).
- `make docs-shots` was re-run. `manifest.json` hashes moved; no PNG changed, because
  `/inventory` renders the same and `/locations` is never captured (ut-docs#900).

## Findings (Opus review, verdict: approve after fixes)

| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | Med | The new key was added to the shrink-only `settingsHandlerKeysWithoutRegistryEntry` baseline instead of getting a registry entry. A tier-`never` entry is not remote-writable, so the reason given for skipping the registry was wrong. | **Fixed**: tier-`never` entry, baseline line removed, registry regenerated (the key also joins the "rarely needed" group in `shop-template-classes.json`), ut-cloud re-pinned. `TestAgentSettingsCatalogue_CoversEverySettingsRegion_4129` then required the key in its `registryOnly` map: it is the second key of the stock-tracking card, whose lock key is `pos.allow_negative_inventory`, the same shape as `payments.tip_presets`. I checked this fix-round diff myself (a re-check of the fixes only). |
| 2 | Low | The route was added to `demoAllowedRoutes` although the design said to leave it out. | **Accepted**: its neighbours (`allow-negative-inventory`, `catalog-pre-pack-unit-price`) and the location write routes are already allowed; `TestDemoRouteClassification` forces every route to be classified. |
| 3 | Low | docs-shots had not been regenerated. | **Fixed**: re-run as described above. |
| 4 | Low | The new `en.json` keys were out of alphabetical order. | **Fixed**: moved to their sorted positions. |
| 5 | Info | The review record was missing. | **Fixed**: this file. |

UX §7 gate (Sonnet): PASS. One wording fix, applied: the hint now says what turning the
switch off does and that it applies to the whole shop, and no longer uses the "fiscal
registration" jargon.

## Verification beyond the automated tests

- TDD: `settings_locations_address_7639_test.go` (3 tests) were written first and failed with
  404 or "missing". The Tester and the Reviewer each re-verified this independently:
  - with the handler writing "1"/"0": `stored = "1", want true` and
    `address fields missing after the toggle is on`;
  - with the route renamed: 404, and both tests red;
  - restored: green.
- Tester (Opus, session model), driven run: real till via `e2e/run-till.sh`, Playwright, at
  1024x600 and 360x740. Ticking the box shows "Saved." and stays ticked after a reload; the
  Locations dialog then shows Street, Postcode and City. Unticking hides them again. No page
  errors and no horizontal scroll.
- Not driven: dark theme, RTL, German, a real cashier login (the cashier/elevation path is
  covered by the httptest test).
- Full `./internal/pages` (454 s) and `./internal/data` suites pass (Dev). Guards pass: i18n,
  i18n-meta, help-topics, help-breadcrumbs, help-terms, rtl-logical-css, compliance-claims,
  data-access, competitor-naming.

Pre-flight: help topic `updated` (inventory step 6) · `make docs-shots` `updated` (manifest only) · `reference/` page `n/a` (no reference page covers till settings toggles) · README `n/a` (not stale) · `en.meta.json` `updated` · till↔cloud mirror (`till-settings-registry.json`) `updated` (paired ut-cloud PR) · review record `updated`.

Deferred: none.
