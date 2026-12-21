# Code review: Plugin Store shows country-matching plugins by default

Date: 2026-12-20. Scope: local only, branch `feat/plugin-store-country-filter`.
Owner request: a UK shop should not see the German fiscal plugin.
Authority: ADR-0129 section 3 (`markets`: empty = every market, informational,
never a safeguard; legal gates stay in `internal/fiscal`), ADR-0172.
No new ADR: this only reads a field the listing already carries.

## Change
- `internal/pages/plugins_store_markets.go`: `storeMarketMatches` (empty
  markets or unknown shop country = show), `storeFilterByCountry`, shop country
  from `common.KeyCountry`, label text from the listing's own codes.
- `PluginStoreHandler` filters the list from the cached catalogue snapshot
  (no new network call). `?all_countries=1` shows everything. Category chips
  and counts are computed after the filter. The listing page
  (`/plugins/store/{id}`), Download and Install never read the filter.
- Template: a checkbox form (GET, works without script, 44px target, labelled)
  shown only when some listing is for another country, plus an "Only for DE, TR"
  tag in the shared badges (tile and listing page).
- Locale keys added to `en.json` with `en.meta.json` entries. Other locales
  come from Weblate (ADR-0160), so no ar/fa/tr edit by design.
- Help topic `plugins.md` updated.

## Review points
- Core neutrality: no country or plugin name added; guard passes.
- Not a safeguard: tests open an off-market listing page with the filter on.
- Offline: filter runs on `GetOrFetch` result, which serves the snapshot.
- Unknown country: nothing filtered and no toggle.
- Security: the query param is compared to the literal "1"; the hidden `type`
  field is HTML-escaped by the template.
- Known limits: state is per page load (query string), not remembered across
  visits; the label shows codes, not country names.

## Not done
- docs-shots: `en/plugins` topic markdown changed, so `guard-docs-shots` needs
  `make docs-shots` in Linux. The seeded sample listings declare no markets, so
  no screenshot pixel should move, but this was not verified. No
  `Docs-Shots-Unchanged` trailer.
- No Playwright spec (no existing spec drives the store list page); Go render
  tests cover it.
