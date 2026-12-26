package data

// Per-country settings (ut-docs#635 → ut-docs#659): the per-jurisdiction
// defaults a shop's country points at — currency, tax, and the archive
// retention window — held as admin-manageable data rather than the
// compile-time slice in internal/pages/setup_page.go.
//
// Not to be confused with SettingsRepo, which owns THIS shop's own key/value
// settings (including which country it is in). One shop, many countries
// available; the shop's choice lives over there.
//
// Two rules here exist because a UI cannot be trusted to hold them:
//
//   - The retention floor is enforced on every write, so no API caller,
//     plugin or future code path can set a shop below it.
//   - Deleting a BUILTIN country restores its shipped defaults instead of
//     removing the row. "Delete" must always land on a state the wizard and
//     the purge gate can still read a legal retention value out of; a missing
//     row for a real jurisdiction is not such a state.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// GlobalArchiveMinDays is ADR-0040's single global retention floor (10 years),
// applied uniformly to every country.
//
// It is deliberately NOT per-jurisdiction. ADR-0040 states it "does not encode
// per-jurisdiction retention minimums (they differ, e.g. DE vs UK)" and that no
// jurisdiction-specific compliance claim is made in code or UI copy — that is
// the product owner's and legal's call. Shipping different statutory values per
// country needs an ADR-0040 amendment first (ut-docs#659).
//
// Admins may RAISE a country's archive_min_days; nothing may lower it below
// this floor.
const GlobalArchiveMinDays int64 = 3650

const (
	// maxCountryCodeLen bounds the code, which doubles as an HTML element id
	// on the admin page. "OTHER" (5) is the longest one we ship.
	maxCountryCodeLen = 8
	// maxTaxRateBP caps a rate at 100%. Nothing legitimate exceeds it, and an
	// unbounded rate silently corrupts every price calculation downstream.
	maxTaxRateBP int64 = 10000
)

// CountrySetting is one jurisdiction's defaults.
type CountrySetting struct {
	Code           string // ISO-3166-1 alpha-2, upper-case; "OTHER" is the wizard's catch-all
	NameKey        string // locale key the UI renders the name by
	Currency       string
	CurrencySymbol string // display only; blank falls back to the currency code
	TaxRateBP      int64  // basis points, not percent
	TaxInclusive   bool
	ArchiveMinDays int64
	IsBuiltin      bool
	UpdatedAt      string
	// DefaultLocale is the BCP-47 tag the setup wizard/Settings derive
	// store.locale from when this country is chosen (ut-docs#1027) — e.g.
	// "de-DE" for DE. Blank ("OTHER", any operator-created country with no
	// opinion) means "don't touch the shop's current locale".
	DefaultLocale string
	// ShadowCustomerDocuments is ADR-0124's per-market fact: "forbidden"
	// means a shadow till in this market must issue no customer document
	// (fiscal.CustomerDocuments). Scanned on read, IGNORED on write:
	// Upsert never takes it from the caller (see Upsert), Delete restores
	// a builtin row's shipped value, and the compiled builtin value is a
	// read-time floor (BuiltinShadowDocumentsForbidden). In
	// builtinCountryDefaults a blank value means "allowed".
	ShadowCustomerDocuments string
	// StarterReducedTaxRateBP is compiled data only (never a column, never
	// synced): the rate the starter "Reduced VAT" tax code takes in this
	// country (ADR-0275). 0 = no single researched reduced rate, so the
	// starter code is switched off instead of guessed. Set only where the
	// statute names one reduced rate and a repo doc cites it.
	StarterReducedTaxRateBP int
}

// builtinCountryDefaults is what Delete restores a builtin country to. It
// mirrors the migration seed exactly (001_init.sql, plus PT from
// 051_builtin_country_pt.sql, ut-docs#2963, plus QA from
// 180_builtin_country_qa.sql, ut-docs#8894, plus the shadow_customer_documents
// column from 062, ADR-0124); TestBuiltinDefaultsMatchMigrationSeed
// asserts the two cannot drift, so this stays a restore source rather than a
// second source of truth.
var builtinCountryDefaults = []CountrySetting{
	// GB reduced 5 %: VATA 1994 s.29A, Sch. 7A (the rate migration 001 seeded).
	{Code: "GB", NameKey: "setup.country.gb", Currency: "GBP", CurrencySymbol: "£", TaxRateBP: 2000, TaxInclusive: true, DefaultLocale: "en-GB", StarterReducedTaxRateBP: 500},
	{Code: "IR", NameKey: "setup.country.ir", Currency: "IRT", TaxRateBP: 1000, TaxInclusive: true, DefaultLocale: "fa-IR"},
	{Code: "US", NameKey: "setup.country.us", Currency: "USD", CurrencySymbol: "$", TaxRateBP: 0, TaxInclusive: false, DefaultLocale: "en-US"},
	// DE reduced 7 %: §12 Abs. 2 UStG (ut-plugin-tax-de README; DSFinV-K
	// REDUCED_1, fiscal.AllowedTaxRateSetBP).
	{Code: "DE", NameKey: "setup.country.de", Currency: "EUR", CurrencySymbol: "€", TaxRateBP: 1900, TaxInclusive: true, DefaultLocale: "de-DE", StarterReducedTaxRateBP: 700},
	{Code: "FR", NameKey: "setup.country.fr", Currency: "EUR", CurrencySymbol: "€", TaxRateBP: 2000, TaxInclusive: true, DefaultLocale: "fr-FR"},
	{Code: "ES", NameKey: "setup.country.es", Currency: "EUR", CurrencySymbol: "€", TaxRateBP: 2100, TaxInclusive: true, DefaultLocale: "es-ES"},
	{Code: "IT", NameKey: "setup.country.it", Currency: "EUR", CurrencySymbol: "€", TaxRateBP: 2200, TaxInclusive: true, DefaultLocale: "it-IT"},
	{Code: "NL", NameKey: "setup.country.nl", Currency: "EUR", CurrencySymbol: "€", TaxRateBP: 2100, TaxInclusive: true, DefaultLocale: "nl-NL"},
	// ADR-0124: PT's shadow_customer_documents is "forbidden" (062).
	// PT reduced (taxa reduzida) 6 %, mainland: CIVA art. 18(1)(a)
	// (ut-docs reference/portugal-compliance.md; 13 % is the intermediate rate).
	{Code: "PT", NameKey: "setup.country.pt", Currency: "EUR", CurrencySymbol: "€", TaxRateBP: 2300, TaxInclusive: true, DefaultLocale: "pt-PT", ShadowCustomerDocuments: shadowDocumentsForbidden, StarterReducedTaxRateBP: 600},
	{Code: "TR", NameKey: "setup.country.tr", Currency: "TRY", CurrencySymbol: "₺", TaxRateBP: 2000, TaxInclusive: true, DefaultLocale: "tr-TR"},
	{Code: "AE", NameKey: "setup.country.ae", Currency: "AED", TaxRateBP: 500, TaxInclusive: true, DefaultLocale: "ar-AE"},
	{Code: "SA", NameKey: "setup.country.sa", Currency: "SAR", TaxRateBP: 1500, TaxInclusive: true, DefaultLocale: "ar-SA"},
	// Qatar has no VAT (ut-docs#8894, epic #8880): 0 % is the wizard prefill.
	{Code: "QA", NameKey: "country.iso.qa", Currency: "QAR", TaxRateBP: 0, TaxInclusive: true, DefaultLocale: "ar-QA"},
	{Code: "IN", NameKey: "setup.country.in", Currency: "INR", CurrencySymbol: "₹", TaxRateBP: 1800, TaxInclusive: true, DefaultLocale: "en-IN"},
	{Code: "PK", NameKey: "setup.country.pk", Currency: "PKR", TaxRateBP: 1800, TaxInclusive: true, DefaultLocale: "ur-PK"},
	{Code: "OTHER", NameKey: "setup.country.other", Currency: "", TaxRateBP: 0, TaxInclusive: true},
}

// BuiltinCountryDefaults returns the shipped defaults, for callers that need
// the canonical list (tests, the migration-drift guard).
func BuiltinCountryDefaults() []CountrySetting {
	out := make([]CountrySetting, len(builtinCountryDefaults))
	for i, c := range builtinCountryDefaults {
		c.ArchiveMinDays = GlobalArchiveMinDays
		c.IsBuiltin = true
		if c.ShadowCustomerDocuments == "" {
			c.ShadowCustomerDocuments = shadowDocumentsAllowed
		}
		out[i] = c
	}
	return out
}

// Values of country_settings.shadow_customer_documents (062's CHECK allows
// exactly these two).
const (
	shadowDocumentsAllowed   = "allowed"
	shadowDocumentsForbidden = "forbidden"
)

// BuiltinShadowDocumentsForbidden reports whether the COMPILED default for
// code says "forbidden": ADR-0124 §1's floor, which a missing, pruned,
// re-defaulted or synced row cannot lower. No I/O, so it cannot fail open;
// fiscal.CustomerDocuments takes it as its builtinForbidden func. The code
// is normalised, like every other lookup here.
func BuiltinShadowDocumentsForbidden(code string) bool {
	def, ok := builtinCountryDefault(normaliseCountryCode(code))
	return ok && def.ShadowCustomerDocuments == shadowDocumentsForbidden
}

// BuiltinStandardTaxRateBP is a builtin country's compiled standard rate
// (the wizard's prefill), ok=false for a country without builtin
// defaults. The starter standard code follows the shop's rate only when it
// equals this one (ADR-0275, review S3).
func BuiltinStandardTaxRateBP(code string) (int, bool) {
	def, ok := builtinCountryDefault(normaliseCountryCode(code))
	if !ok {
		return 0, false
	}
	return int(def.TaxRateBP), true
}

// BuiltinStarterReducedTaxRateBP is the starter "Reduced VAT" rate for a
// country (ADR-0275), ok=false when there is no single researched one
// (TR has 10 % and 1 %, ut-docs reference/turkey-compliance.md §4; most
// others are not researched here). Never a guess.
func BuiltinStarterReducedTaxRateBP(code string) (int, bool) {
	def, ok := builtinCountryDefault(normaliseCountryCode(code))
	if !ok || def.StarterReducedTaxRateBP <= 0 {
		return 0, false
	}
	return def.StarterReducedTaxRateBP, true
}

func builtinCountryDefault(code string) (CountrySetting, bool) {
	for _, c := range BuiltinCountryDefaults() {
		if c.Code == code {
			return c, true
		}
	}
	return CountrySetting{}, false
}

// CountrySettingsRepo owns all SQL for the country_settings table.
type CountrySettingsRepo struct {
	db *sql.DB
}

func NewCountrySettingsRepo(db *sql.DB) *CountrySettingsRepo {
	return &CountrySettingsRepo{db: db}
}

var countrySettingsObs = newRepoObservability("country_settings")

// normaliseCountryCode makes the code a stable join key with the wizard and
// with settings' KeyCountry, rather than trusting whatever a caller typed.
func normaliseCountryCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}

// countrySettingsCols is what Upsert writes from the caller;
// countrySettingsReadCols adds the read-only shadow_customer_documents
// column (ADR-0124), which Upsert sets on insert only, never from the caller.
const countrySettingsCols = `code, name_key, currency, currency_symbol, tax_rate_bp, tax_inclusive, archive_min_days, is_builtin, updated_at, default_locale`

const countrySettingsReadCols = countrySettingsCols + `, shadow_customer_documents`

func scanCountrySetting(sc interface{ Scan(...any) error }) (CountrySetting, error) {
	var c CountrySetting
	var inclusive, builtin int
	if err := sc.Scan(&c.Code, &c.NameKey, &c.Currency, &c.CurrencySymbol, &c.TaxRateBP, &inclusive, &c.ArchiveMinDays, &builtin, &c.UpdatedAt, &c.DefaultLocale, &c.ShadowCustomerDocuments); err != nil {
		return CountrySetting{}, err
	}
	c.TaxInclusive = inclusive == 1
	c.IsBuiltin = builtin == 1
	return c, nil
}

// List returns every configured country, ordered by code.
func (r *CountrySettingsRepo) List(ctx context.Context) ([]CountrySetting, error) {
	var err error
	done := countrySettingsObs.trace("list")
	defer func() { done(err) }()

	rows, err := r.db.QueryContext(ctx, `SELECT `+countrySettingsReadCols+` FROM country_settings ORDER BY code`)
	if err != nil {
		return nil, countrySettingsObs.wrapf("list", "list country settings", err)
	}
	defer rows.Close()
	var out []CountrySetting
	for rows.Next() {
		c, serr := scanCountrySetting(rows)
		if serr != nil {
			err = serr
			return nil, countrySettingsObs.wrapf("list", "scan country setting", err)
		}
		out = append(out, c)
	}
	if err = rows.Err(); err != nil {
		return nil, countrySettingsObs.wrapf("list", "iterate country settings", err)
	}
	return out, nil
}

// Get returns one country by code. The code is normalised, so callers may pass
// whatever the wizard or a settings row gave them.
func (r *CountrySettingsRepo) Get(ctx context.Context, code string) (CountrySetting, bool, error) {
	var err error
	done := countrySettingsObs.trace("get")
	defer func() { done(err) }()

	row := r.db.QueryRowContext(ctx, `SELECT `+countrySettingsReadCols+` FROM country_settings WHERE code = ?`, normaliseCountryCode(code))
	c, err := scanCountrySetting(row)
	if err == sql.ErrNoRows {
		err = nil
		return CountrySetting{}, false, nil
	}
	if err != nil {
		return CountrySetting{}, false, countrySettingsObs.wrapf("get", "get country setting %s", err, code)
	}
	return c, true, nil
}

// ShadowCustomerDocuments reads one country's STORED
// shadow_customer_documents value (ADR-0124). found=false means no row. The
// compiled floor is BuiltinShadowDocumentsForbidden; fiscal.CustomerDocuments
// combines the two. Satisfies fiscal.CountryDocumentsReader.
func (r *CountrySettingsRepo) ShadowCustomerDocuments(ctx context.Context, code string) (string, bool, error) {
	var err error
	done := countrySettingsObs.trace("shadow_customer_documents")
	defer func() { done(err) }()

	var v string
	err = r.db.QueryRowContext(ctx, `SELECT shadow_customer_documents FROM country_settings WHERE code = ?`, normaliseCountryCode(code)).Scan(&v)
	if err == sql.ErrNoRows {
		err = nil
		return "", false, nil
	}
	if err != nil {
		return "", false, countrySettingsObs.wrapf("shadow_customer_documents", "read shadow_customer_documents for %s", err, code)
	}
	return v, true, nil
}

// validateCountrySetting holds the rules that must survive any caller. The
// retention floor is the load-bearing one: enforcing it only in the settings
// form would leave every other write path free to drop a shop below it.
func validateCountrySetting(c *CountrySetting) error {
	c.Code = normaliseCountryCode(c.Code)
	if c.Code == "" {
		return fmt.Errorf("country code is required")
	}
	// Codes are A-Z0-9 only. Besides being what a country code is, the admin
	// page uses the code as an HTML element id to bind each row's inputs to
	// its form — a code carrying whitespace or punctuation would silently
	// break that association rather than fail visibly.
	if len(c.Code) > maxCountryCodeLen {
		return fmt.Errorf("country code %q is longer than %d characters", c.Code, maxCountryCodeLen)
	}
	for _, r := range c.Code {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return fmt.Errorf("country code %q must contain only letters and digits", c.Code)
		}
	}
	if c.TaxRateBP < 0 {
		return fmt.Errorf("tax rate must not be negative (got %d bp)", c.TaxRateBP)
	}
	if c.TaxRateBP > maxTaxRateBP {
		return fmt.Errorf("tax rate %d bp is above the %d bp (%d%%) maximum", c.TaxRateBP, maxTaxRateBP, maxTaxRateBP/100)
	}
	if c.ArchiveMinDays < GlobalArchiveMinDays {
		return fmt.Errorf(
			"archive retention for %s must be at least %d days (ADR-0040's global floor); raising it is allowed, lowering it is not",
			c.Code, GlobalArchiveMinDays)
	}
	if c.NameKey == "" {
		if def, ok := builtinCountryDefault(c.Code); ok {
			c.NameKey = def.NameKey
		} else {
			// Operator-created country: render it by its own code rather than
			// inventing a locale key that no locale file would carry.
			c.NameKey = ""
		}
	}
	return nil
}

// Upsert creates or updates a country. is_builtin is NOT caller-controlled: a
// code we ship defaults for stays builtin, and anything else is an
// operator-created country, so a caller cannot mark its own row builtin (which
// would change what Delete does to it).
//
// shadow_customer_documents (ADR-0124) is not caller-controlled either, in
// either direction: c.ShadowCustomerDocuments is ignored. An insert takes the
// builtin value for the code, or "allowed" for an operator-created country;
// an update keeps the stored value (the column is not in the DO UPDATE list).
func (r *CountrySettingsRepo) Upsert(ctx context.Context, c CountrySetting) error {
	var err error
	done := countrySettingsObs.trace("upsert")
	defer func() { done(err) }()

	if err = validateCountrySetting(&c); err != nil {
		return err
	}
	def, isBuiltin := builtinCountryDefault(c.Code)
	shadowDocs := shadowDocumentsAllowed
	if isBuiltin {
		shadowDocs = def.ShadowCustomerDocuments
	}

	inclusive, builtin := 0, 0
	if c.TaxInclusive {
		inclusive = 1
	}
	if isBuiltin {
		builtin = 1
	}
	_, err = r.db.ExecContext(ctx, `
INSERT INTO country_settings (`+countrySettingsReadCols+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(code) DO UPDATE SET
	name_key         = excluded.name_key,
	currency         = excluded.currency,
	currency_symbol  = excluded.currency_symbol,
	tax_rate_bp      = excluded.tax_rate_bp,
	tax_inclusive    = excluded.tax_inclusive,
	archive_min_days = excluded.archive_min_days,
	is_builtin       = excluded.is_builtin,
	updated_at       = excluded.updated_at,
	default_locale   = excluded.default_locale`,
		c.Code, c.NameKey, c.Currency, c.CurrencySymbol, c.TaxRateBP, inclusive,
		c.ArchiveMinDays, builtin, time.Now().UTC().Format(time.RFC3339), c.DefaultLocale, shadowDocs)
	if err != nil {
		return countrySettingsObs.wrapf("upsert", "upsert country setting %s", err, c.Code)
	}
	return nil
}

// Delete removes an operator-created country, but RESTORES a builtin one to
// its shipped defaults rather than removing it (ut-docs#659).
//
// The product owner asked for admin deletion of these configs; taken literally
// that would let a shop delete the row its retention window is read from and
// end up with no configured minimum at all for a real jurisdiction. Restoring
// keeps the capability (the customisation is gone) while guaranteeing the
// purge gate and the wizard always have a value to read.
func (r *CountrySettingsRepo) Delete(ctx context.Context, code string) error {
	var err error
	done := countrySettingsObs.trace("delete")
	defer func() { done(err) }()

	code = normaliseCountryCode(code)
	if def, ok := builtinCountryDefault(code); ok {
		if err = r.Upsert(ctx, def); err != nil {
			return err
		}
		// Upsert keeps a stored shadow_customer_documents on update by
		// design, so restoring the shipped value is Delete's own write
		// (ADR-0124 §1).
		_, err = r.db.ExecContext(ctx, `UPDATE country_settings SET shadow_customer_documents = ? WHERE code = ?`, def.ShadowCustomerDocuments, code)
		if err != nil {
			return countrySettingsObs.wrapf("delete", "restore shadow_customer_documents for %s", err, code)
		}
		return nil
	}
	_, err = r.db.ExecContext(ctx, `DELETE FROM country_settings WHERE code = ?`, code)
	if err != nil {
		return countrySettingsObs.wrapf("delete", "delete country setting %s", err, code)
	}
	return nil
}
