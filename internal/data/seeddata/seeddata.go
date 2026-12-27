// Package seeddata is the single source of truth for the demo ("sample
// data") grocery catalogue (ut-docs#539) and its companion demo customers
// + promo codes (ut-docs#567).
//
// Before the ADR-0074 migration squash (ut-docs#1425), the catalogue was
// seeded unconditionally by 001_init.sql until migration 036 made it
// opt-in; the demo customers/promo codes went the same way at migration
// 038 (ut-docs#567). Both migrations are gone — 001_init.sql now carries
// no demo rows at all (opt-in from the very first boot) — but the runtime
// behaviour they introduced is unchanged: opt-in via the setup wizard
// checkbox (data.DemoSeedRepo.SeedDemoCatalogue /
// SeedDemoCustomersPromos) and removable via Settings → "Remove sample
// data". Tests in this package and in internal/db guard that the ID lists
// and the seed rows never drift apart from each other.
package seeddata

import (
	_ "embed"
	"fmt"
	"regexp"
	"strings"
)

// DemoCatalogueSQL (re)inserts the full demo catalogue: categories, brands,
// items (flagged is_sample_data = 1), barcodes, images, variants, variant
// barcodes, inventory, price history and shortcut buttons. INSERT OR IGNORE
// throughout, so it is idempotent; an operator's clashing SKU, barcode or
// tax-code name skips only the affected demo rows (ut-docs#2639); a
// clashing brand name (ut-docs#2697) instead falls the affected item(s)
// back to brand_id NULL, since brand is optional item metadata rather than
// a row with its own dependents to skip. Requires the structural defaults
// (tax codes, stock locations) that every till has from 001_init.sql.
//
//go:embed demo_catalogue.sql
var DemoCatalogueSQL string

// DemoCountryTaxCTE is a WITH clause naming demo_country_tax(country,
// item_id, from_code, to_code, seeded_name): per-country tax codes for the sample items
// (ADR-0275). The caller appends its own SELECT; nothing is written, so a
// page view can read it without a transaction (review S2).
//
//go:embed demo_country_tax.sql
var DemoCountryTaxCTE string

// demoCountryTaxRow matches one data row's leading country literal.
var demoCountryTaxRow = regexp.MustCompile(`(?m)^\s*\('([A-Za-z]+)',`)

// demoCountryTaxCountries is the set of countries with rows in
// demo_country_tax.sql, read from the data file itself (no list in Go).
var demoCountryTaxCountries = func() map[string]bool {
	out := map[string]bool{}
	for _, m := range demoCountryTaxRow.FindAllStringSubmatch(DemoCountryTaxCTE, -1) {
		out[strings.ToUpper(m[1])] = true
	}
	return out
}()

// DemoCountryTaxHasRows reports whether demo_country_tax.sql has rows for
// the (upper-case) country code; without rows the sample items keep their
// seeded links and no query is needed.
func DemoCountryTaxHasRows(country string) bool {
	return demoCountryTaxCountries[strings.ToUpper(strings.TrimSpace(country))]
}

// DemoIDsSQL loads the demo catalogue's item/category/brand IDs into
// per-connection TEMP tables (demo_seed_items / demo_seed_categories /
// demo_seed_brands) for RemoveDemoSQL to target precisely.
//
//go:embed demo_ids.sql
var DemoIDsSQL string

// RemoveDemoSQL deletes every UNTOUCHED demo row (see the file's header for
// the exact safety rule) and drops the TEMP ID tables again. Must run on the
// same connection as DemoIDsSQL, after it. This is the STRICT variant
// (requires sku/name/base_price still pristine) — DemoSeedRepo.
// RemoveDemoCatalogue picks this one when the till has real (non-sample)
// trading history; see RemoveDemoRelaxedSQL for the other case.
//
//go:embed remove_demo.sql
var RemoveDemoSQL string

// RemoveDemoRelaxedSQL is RemoveDemoSQL minus the pristine sku/name/
// base_price match (ut-docs#1840) — every trading-history/held-basket
// safety clause is identical. DemoSeedRepo.RemoveDemoCatalogue picks this
// variant only when the till as a whole has no non-sample trading history,
// so an edited-but-otherwise-untouched demo item is removable too. Must
// run on the same connection as DemoIDsSQL, after it, exactly like
// RemoveDemoSQL. See the file's own header for the full reasoning.
//
//go:embed remove_demo_relaxed.sql
var RemoveDemoRelaxedSQL string

// DemoCustomersPromosSQL (re)inserts the 3 demo customers + 3 demo promo
// codes (ut-docs#567), every row flagged is_sample_data = 1. The opt-in
// companion to DemoCatalogueSQL — same idempotent INSERT OR IGNORE shape.
//
//go:embed demo_customers_promos.sql
var DemoCustomersPromosSQL string

// DemoCustomersPromosIDsSQL loads the demo customer IDs / promo codes into
// per-connection TEMP tables (demo_seed_customers / demo_seed_promos) for
// RemoveDemoCustomersPromosSQL to target precisely.
//
//go:embed demo_customers_promos_ids.sql
var DemoCustomersPromosIDsSQL string

// RemoveDemoCustomersPromosSQL deletes every UNTOUCHED demo customer/promo
// row (see the file's header for the safety rule — different from the
// catalogue's, since this schema can't track promo-code redemption) and
// drops the TEMP ID tables again. Must run on the same connection as
// DemoCustomersPromosIDsSQL, after it. This is the STRICT variant (requires
// a promo's fields to still be pristine) — DemoSeedRepo.
// RemoveDemoCustomersPromos picks this one when the till has real trading
// history; see RemoveDemoCustomersPromosRelaxedSQL for the other case.
//
//go:embed remove_demo_customers_promos.sql
var RemoveDemoCustomersPromosSQL string

// RemoveDemoCustomersPromosRelaxedSQL is RemoveDemoCustomersPromosSQL minus
// the promotion's pristine field match (ut-docs#1858) — every reference-based
// safety clause (customer_id IS NULL, no sale/held/targeting reference) is
// identical, and the customer section is unchanged (customers never had a
// pristine-match rule). DemoSeedRepo.RemoveDemoCustomersPromos picks this
// variant only when the till as a whole has no non-sample trading history,
// so a merely-deactivated (or otherwise edited) demo promo is removable too —
// mirrors RemoveDemoRelaxedSQL's relationship to RemoveDemoSQL exactly. Must
// run on the same connection as DemoCustomersPromosIDsSQL, after it.
//
//go:embed remove_demo_customers_promos_relaxed.sql
var RemoveDemoCustomersPromosRelaxedSQL string

// ItemIDs / CategoryIDs / BrandIDs / VariantIDs / TaxCodeIDs mirror the SQL assets for
// Go-side callers and cross-checking tests.
var (
	ItemIDs = idRange("itm%03d", 52)

	CategoryIDs = []string{
		"cat_bakery", "cat_clean", "cat_dairy", "cat_drink", "cat_food",
		"cat_frozen", "cat_house", "cat_personal", "cat_produce", "cat_snack",
	}

	BrandIDs = []string{
		"br_coca", "br_generic", "br_heinz", "br_kell",
		"br_nestle", "br_pepsi", "br_unilev", "br_walk",
	}

	VariantIDs = idRange("var%03d", 12)

	// TaxCodeIDs is the one demo tax code (ut-docs#167) the café items use —
	// a dine-in/takeaway pair, removed with the catalogue once unused.
	TaxCodeIDs = []string{"tax_demo_cafe"}

	// DemoCustomerIDs / DemoPromoCodes (ut-docs#567) mirror
	// demo_customers_promos_ids.sql for Go-side callers and cross-checking
	// tests.
	DemoCustomerIDs = []string{"cust-001", "cust-002", "cust-003"}
	DemoPromoCodes  = []string{"PROMO50", "PROMO500", "DISC10"}
)

func idRange(format string, n int) []string {
	ids := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		ids = append(ids, fmt.Sprintf(format, i))
	}
	return ids
}
