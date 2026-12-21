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

## Fable review findings and fixes

Red tests first (commit 2812bade5:
`internal/data/starter_tax_codes_review_test.go`,
`internal/pages/starter_tax_codes_review_test.go`), then the fix.

- **S1** "Use these rates" (and the sample-data load) left the tax
  plugin's `takeaway_rate_overrides` entry for the café code at 5 %: the
  reconcile is add-only. New `PluginRepo.ReplaceJSONMapSettingEntries`
  replaces an entry only while it still holds the old value (a manager's
  own value is kept), same transaction/seal/refuse-to-clobber rules as the
  merge, and fires the bus-generation bump. Called from every pass
  (`followStarterTakeawayOverrides`); the owner is found by its
  `tax.rate.ask` hook, no plugin id. Tests
  `TestStarterTaxCodes_ApplyUpdatesTheTaxPluginsTakeawayOverride`,
  `..._ApplyKeepsAManagersOwnTakeawayOverride`,
  `TestLoadSampleData_TradingGermanTillGetsGermanSampleRates`.
- **S2** every GET of Catalog > Tax codes counted sample items with a dry
  run in `BeginTx` (= `BEGIN IMMEDIATE`). `demo_country_tax.sql` is now a
  `WITH` clause (no temp table); `PlanStarterSampleItems` works out the
  target codes' state after the plan in Go and runs one plain `SELECT
  COUNT(*)`, and skips all queries when the file has no rows for the
  country (`seeddata.DemoCountryTaxHasRows`, read from the file). Test
  `TestPlanStarterSampleItems_ReadOnlyWhileAnotherWriterHoldsTheLock`
  (red: blocked 5 s behind a writer).
- **S3** `tax_std` took the wizard rate with no check. A code following
  the standard rate changes only when the shop's rate equals the country's
  built-in standard rate (`data.BuiltinStandardTaxRateBP`); every target
  rate passes `taxCodeRatesRefusedForCountry` (`fiscal.AllowedTaxRateSetBP`,
  ADR-0136 Decision 8) before any write. Otherwise the code is listed for
  review. Tests `TestApplyStarterTaxCodes_StandardOnlyAtTheCountrysStandardRate`,
  `TestSetupPOST_GermanShopAtANonStandardRateKeepsStarterCode`,
  `TestStarterTaxCodes_NonStandardRateIsListedForReview`.
- **S4** cloud-linked codes still on the UK seed rates were skipped
  silently. Never overwritten, now listed for review (new
  `taxcodes.starter.review_check` line). Tests
  `TestStarterTaxCodes_CloudLinkedSeededCodeIsListedForReview`,
  `TestStarterTaxCodes_CloudLinkedCodeIsListedForReview`.
- **S5** sample data on a trading till kept UK links. `OnlyIfNoSales`
  now guards only the till's own codes; the café code and the sample item
  moves run regardless (items still move only to a code already at the
  country's rate). `ErrStarterTaxCodesTillHasSales` is gone. Test
  `TestApplyStarterTaxCodes_TradingTillStillFixesSampleData`.
- Nits: (a) country name via `countryDisplayName` (code when unknown,
  `TestStarterTaxCodes_UnknownCountryNamedByItsCode`); (b) rates via
  `httpx.FormatPercentDisplay` (`TestStarterRateText_UsesTheLocalesPercent`);
  (c) café rename skipped when the name exists
  (`TestApplyStarterTaxCodes_CafeRenameSkippedOnNameClash`); (d) the
  no-sales check also reads `sales_archive`
  (`TestApplyStarterTaxCodes_ArchivedSalesCountAsSales`); (e) sample-only
  wording (`taxcodes.starter.title_sample`, `message_sample`,
  `apply_confirm_sample`; `TestStarterTaxCodes_SampleOnlyWarningTalksAboutSampleItems`).
- Also: `seeddata.go` had split `DemoIDsSQL`'s doc comment; fixed.
- Help topic `tax-codes` steps 6 and 7 updated; ADR-0275 updated in
  ut-docs#8610.
