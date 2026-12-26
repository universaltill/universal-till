-- 180_builtin_country_qa.sql — ut-docs#8894 (Qatar, epic #8880).
-- Adds QA to the builtin country_settings rows: QAR, 0 % tax,
-- tax-inclusive pricing and the ar-QA locale, at ADR-0040's global archive
-- floor. Mirrors data.builtinCountryDefaults, which
-- TestBuiltinDefaultsMatchMigrationSeed pins to this row.
--
-- Additive rather than an edit to 001_init.sql's seed: 001 is frozen
-- (ADR-0100) and verifyAppliedMigrations hard-fails any checksum drift.
--
-- Qatar has no VAT; 0 % is only a wizard prefill, and nothing here claims
-- compliance for Qatar (ADR-0040).
--
-- updated_at is the seed's epoch, like every other builtin row, so the row
-- never outranks an operator's own edit in admin sync.
--
-- A till whose operator already created a custom QA country keeps every
-- value they chose. The row is only promoted to builtin, and a blank
-- name_key gains the locale key. Re-running is a no-op.
INSERT INTO country_settings
    (code, name_key, currency, currency_symbol, tax_rate_bp, tax_inclusive, archive_min_days, is_builtin, updated_at, default_locale)
VALUES
    ('QA', 'country.iso.qa', 'QAR', '', 0, 1, 3650, 1, '1970-01-01T00:00:00Z', 'ar-QA')
ON CONFLICT(code) DO UPDATE SET
    is_builtin = 1,
    name_key   = CASE WHEN country_settings.name_key = '' THEN excluded.name_key ELSE country_settings.name_key END;
