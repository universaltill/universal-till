# 2026-12-21 — Starter tax codes follow the shop's country (ADR-0275)

## Bug

The 2026-12-20 plugin test sold crisps in a German test shop at 20 % VAT
(`ut-plugin-tax-de` 0.16.3 installed, no TSE connected). Root cause:

- Migration 001 seeds every till with `tax_std` "Standard VAT" 2000 bp,
  `tax_red` "Reduced VAT" 500 bp, `tax_zero` 0 bp: the UK's rates. The
  sample catalogue adds `tax_demo_cafe` 2000/500.
- The wizard saved Germany's 19 % as `store.tax_rate`, but that default
  applies only to a line with no tax code (`pos.effectiveTaxRateBPFor`,
  ut-docs#3250). Every sample item has one.
- `ut-plugin-tax-de` answers `tax.rate.ask` only for takeaway overrides
  (ADR-0035) and declines the rest, so nothing corrected the base rate.

## Fix

- `internal/data/starter_tax_codes_repo.go`: `PlanStarterTaxCodes` /
  `ApplyStarterTaxCodes` re-rate untouched starter codes (exact seeded
  name and rates, active, no `cloud_links` row) to the shop's standard and
  starter reduced rate, one transaction, one `audit_log` row per code
  (`tax_code` / `starter_rates_applied`, before and after). Names are kept
  (ADR-0162 §4 adopts by name) except the sample café code. No reduced
  rate known: `tax_red` is switched off unless an item uses it.
- `data.BuiltinStarterReducedTaxRateBP`: compiled per-country starter
  reduced rate with cited statute (GB 500, DE 700, PT 600; none for TR or
  others). No schema, nothing synced.
- Setup (`POST /api/setup`) applies it on a till with no sales; sample
  data applies it before the German takeaway reconcile.
- Existing tills: Catalog > Tax codes shows a warning with each code's
  current and correct rate and a confirmed "Use these rates" action
  (`POST /api/catalog/tax-codes/apply-starter-rates`, tax_code_management).
  Past sales keep their stored per-line rate.
- Sample items: `seeddata/demo_country_tax.sql` (data, no country in Go)
  moves each sample item still on its seeded code to the country's code
  (DE: food 7 %, drinks other than milk 19 %, §12 Abs. 2 Nr. 1 UStG +
  Anlage 2); one audit row per item. Found on the Mac till: the sample
  butter was zero-rated (UK) in a German shop. Red test db05b10f8.
- `remove_demo*.sql`: a café code re-rated by the till is still removed
  with the sample data while it holds the values its audit row wrote.
- Help topic `tax-codes` updated; ADR-0275 (ut-docs#8610) records the
  decision and narrows ADR-0035.

## Tests (red first, commit 39fe05c79)

- `internal/data/starter_tax_codes_test.go`: fresh DE till → 1900/700 +
  audit; UK unchanged; no known reduced rate deactivates; edited and
  cloud-linked skipped; `OnlyIfNoSales` refuses a trading till while the
  manual action works and leaves the sale untouched; sample café code
  re-rated and still removable; seeds pinned.
- `internal/pages/starter_tax_codes_test.go`: DE setup → 1900/700 and
  sample café 1900/700 (red: 2000); UK setup → 2000/500; existing DE till
  warns, applies on request, audits, keeps the past sale; UK no warning.

## Review

Fable review of the final diff: see the PR.
