package data

import (
	"context"
	"database/sql"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// Found by the 2026-12-20 plugin test: a German shop sold crisps at 20 %
// VAT. Migration 001 seeds every till with the UK's starter tax codes
// (tax_std "Standard VAT" 20 %, tax_red "Reduced VAT" 5 %) and nothing ever
// re-rated them for the shop's country; ut-plugin-tax-de only switches
// takeaway rates (ADR-0035), so every line kept the UK rate.

func openStarterTaxDB(t *testing.T) *sql.DB {
	t.Helper()
	dbo, err := db.Open(testsupport.MigratedDBFile(t, "starter-tax.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { dbo.Close() })
	return dbo.DB
}

type taxRow struct {
	name     string
	rate     int
	takeaway sql.NullInt64
	active   bool
}

func readTaxRow(t *testing.T, db *sql.DB, id string) taxRow {
	t.Helper()
	var r taxRow
	if err := db.QueryRow(`SELECT name, rate_basis_points, takeaway_rate_basis_points, is_active FROM tax_codes WHERE id = ?`, id).
		Scan(&r.name, &r.rate, &r.takeaway, &r.active); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return r
}

func deStarterRates(t *testing.T) StarterTaxRates {
	t.Helper()
	red, ok := BuiltinStarterReducedTaxRateBP("DE")
	if !ok || red != 700 {
		t.Fatalf("DE starter reduced rate = %d ok=%v, want 700 (§12 Abs. 2 UStG)", red, ok)
	}
	return StarterTaxRates{StandardBP: 1900, CountryStandardBP: 1900, HasCountryStandard: true, ReducedBP: red, HasReduced: true}
}

func TestBuiltinStarterReducedRates(t *testing.T) {
	for code, want := range map[string]int{"GB": 500, "DE": 700, "PT": 600} {
		if got, ok := BuiltinStarterReducedTaxRateBP(code); !ok || got != want {
			t.Errorf("%s starter reduced rate = %d ok=%v, want %d", code, got, ok, want)
		}
	}
	// Countries with more than one reduced rate (TR 10 %/1 %, FR, ES, IT, ...)
	// or none researched: no starter reduced rate, never a guess.
	for _, code := range []string{"TR", "FR", "US", "QA", "OTHER", "ZZ", ""} {
		if got, ok := BuiltinStarterReducedTaxRateBP(code); ok {
			t.Errorf("%s must have no starter reduced rate, got %d", code, got)
		}
	}
}

func TestApplyStarterTaxCodes_FreshGermanTill(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	ctx := context.Background()

	plan, err := repo.PlanStarterTaxCodes(ctx, deStarterRates(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 2 {
		t.Fatalf("plan for a fresh DE till = %+v, want tax_std and tax_red", plan)
	}

	applied, err := repo.ApplyStarterTaxCodes(ctx, deStarterRates(t), StarterTaxApply{OnlyIfNoSales: true, Reason: "setup"})
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 2 {
		t.Fatalf("applied = %+v, want 2 changes", applied)
	}
	if r := readTaxRow(t, db, "tax_std"); r.rate != 1900 || r.name != "Standard VAT" || !r.active {
		t.Errorf("tax_std = %+v, want Standard VAT 1900 active (name kept: cloud adoption matches it)", r)
	}
	if r := readTaxRow(t, db, "tax_red"); r.rate != 700 || r.name != "Reduced VAT" || !r.active {
		t.Errorf("tax_red = %+v, want Reduced VAT 700 active", r)
	}
	if r := readTaxRow(t, db, "tax_zero"); r.rate != 0 {
		t.Errorf("tax_zero = %+v, want 0", r)
	}
	var audits int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'tax_code' AND action = 'starter_rates_applied'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 2 {
		t.Errorf("audit rows = %d, want one per changed code", audits)
	}
	// Idempotent: nothing left to change.
	if plan, _ := repo.PlanStarterTaxCodes(ctx, deStarterRates(t)); len(plan) != 0 {
		t.Errorf("plan after apply = %+v, want empty", plan)
	}
}

func TestApplyStarterTaxCodes_UKTillUnchanged(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	red, _ := BuiltinStarterReducedTaxRateBP("GB")
	plan, err := repo.PlanStarterTaxCodes(context.Background(), StarterTaxRates{StandardBP: 2000, CountryStandardBP: 2000, HasCountryStandard: true, ReducedBP: red, HasReduced: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 0 {
		t.Fatalf("a UK till's starter codes already match: plan = %+v", plan)
	}
}

// No known single reduced rate: the UK's 5 % starter is switched off
// (unless an item uses it), never left active at a foreign rate.
func TestApplyStarterTaxCodes_NoKnownReducedRateDeactivates(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	if _, err := repo.ApplyStarterTaxCodes(context.Background(), StarterTaxRates{StandardBP: 2000}, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	if r := readTaxRow(t, db, "tax_red"); r.active || r.rate != 500 {
		t.Errorf("tax_red = %+v, want inactive (rate untouched)", r)
	}
	if r := readTaxRow(t, db, "tax_std"); r.rate != 2000 {
		t.Errorf("tax_std = %+v, want 2000", r)
	}
}

// A starter code that only a modifier option uses is in use as well: it is
// named, not switched off.
func TestApplyStarterTaxCodes_CodeOnlyAnOptionUsesStaysOn(t *testing.T) {
	db := openStarterTaxDB(t)
	repo, ctx, want := NewCatalogRepo(db), context.Background(), StarterTaxRates{StandardBP: 2000}
	for _, q := range []string{
		`UPDATE items SET tax_code_id = NULL WHERE tax_code_id = 'tax_red'`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g-starter', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name, tax_code_id) VALUES ('o-starter', 'g-starter', 'Cow', 'tax_red')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	review, err := repo.StarterTaxCodeNeedsReview(ctx, want)
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, r := range review {
		named = named || r.ID == "tax_red" && r.InUse
	}
	if _, err := repo.ApplyStarterTaxCodes(ctx, want, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	if r := readTaxRow(t, db, "tax_red"); !named || !r.active {
		t.Errorf("tax_red = %+v, named as in use: %v; want active and named", r, named)
	}
}

// A code the shop has edited, or one the cloud catalogue owns, is never
// touched.
func TestApplyStarterTaxCodes_SkipsEditedAndCloudLinked(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	if _, err := db.Exec(`UPDATE tax_codes SET rate_basis_points = 1600 WHERE id = 'tax_std'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('tax_code', 'c-1', 'tax_red', 1, '2026-01-01T00:00:00Z')`); err != nil { // fixed-date:ok not read by a clock check
		t.Fatal(err)
	}
	plan, err := repo.PlanStarterTaxCodes(context.Background(), deStarterRates(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 0 {
		t.Fatalf("edited/linked codes must not be planned: %+v", plan)
	}
}

// Setup's automatic pass only runs on a till that has never sold: a
// trading shop changes its codes itself, from the warning.
func TestApplyStarterTaxCodes_OnlyIfNoSalesRefusesTradingTill(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	if _, err := db.Exec(`INSERT INTO sales (id, receipt_no, created_at, subtotal, tax_total, total, status) VALUES ('s1', 'R-1', '2026-01-01T00:00:00Z', 100, 20, 120, 'completed')`); err != nil { // fixed-date:ok not read by a clock check
		t.Fatalf("insert sale: %v", err)
	}
	// The till's own codes are left alone; the pass itself does not fail
	// (its sample-data part still runs, review S5).
	if _, err := repo.ApplyStarterTaxCodes(context.Background(), deStarterRates(t), StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatalf("automatic pass on a trading till: %v", err)
	}
	if r := readTaxRow(t, db, "tax_std"); r.rate != 2000 {
		t.Fatalf("tax_std changed on a trading till: %+v", r)
	}
	// The operator's explicit action is allowed; sales keep their own rate.
	if _, err := repo.ApplyStarterTaxCodes(context.Background(), deStarterRates(t), StarterTaxApply{Reason: "operator"}); err != nil {
		t.Fatal(err)
	}
	var tax int
	if err := db.QueryRow(`SELECT tax_total FROM sales WHERE id = 's1'`).Scan(&tax); err != nil || tax != 20 {
		t.Fatalf("historical sale changed: tax_total=%d err=%v", tax, err)
	}
}

// The sample café code ("Café dine-in 20% / takeaway 5%") follows the shop's
// country too, and is renamed so its name no longer states UK rates.
func TestApplyStarterTaxCodes_DemoCafeCode(t *testing.T) {
	db := openStarterTaxDB(t)
	repo := NewCatalogRepo(db)
	if err := NewDemoSeedRepo(db).SeedDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ApplyStarterTaxCodes(context.Background(), deStarterRates(t), StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	r := readTaxRow(t, db, "tax_demo_cafe")
	if r.rate != 1900 || !r.takeaway.Valid || r.takeaway.Int64 != 700 || r.name != StarterDemoCafeTaxCodeName {
		t.Fatalf("tax_demo_cafe = %+v, want %q 1900/700", r, StarterDemoCafeTaxCodeName)
	}
	// Removing the sample data still removes it once no item uses it.
	if _, _, err := NewDemoSeedRepo(db).RemoveDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM tax_codes WHERE id = 'tax_demo_cafe'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the country-rated sample café code must still be removed with the sample data")
	}
}

// The pristine values here must be exactly what the seeds write, or no
// starter code would ever be recognised.
func TestStarterTaxCodesMatchSeeds(t *testing.T) {
	db := openStarterTaxDB(t)
	if err := NewDemoSeedRepo(db).SeedDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range starterTaxCodes {
		r := readTaxRow(t, db, s.id)
		if r.name != s.name || r.rate != s.rate || !sameTakeaway(r.takeaway, s.takeaway) {
			t.Errorf("%s seeded as %+v, starterTaxCodes says %q %d %v", s.id, r, s.name, s.rate, s.takeaway)
		}
	}
}

// The sample catalogue's item-to-code links are the UK's too (zero-rated
// food, standard-rated crisps). In Germany food is 7 % and drinks other
// than milk are 19 % (§12 Abs. 2 Nr. 1 UStG, Anlage 2): a German shop's
// sample items move to those codes; a UK shop's do not move.
func TestApplyStarterTaxCodes_SampleItemsFollowCountry(t *testing.T) {
	itemCode := func(db *sql.DB, id string) string {
		var c string
		if err := db.QueryRow(`SELECT tax_code_id FROM items WHERE id = ?`, id).Scan(&c); err != nil {
			t.Fatalf("item %s: %v", id, err)
		}
		return c
	}
	db := openStarterTaxDB(t)
	if err := NewDemoSeedRepo(db).SeedDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
	rates := deStarterRates(t)
	rates.Country = "DE"
	if _, err := NewCatalogRepo(db).ApplyStarterTaxCodes(context.Background(), rates, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		"itm009": "tax_red", // butter: was zero-rated
		"itm011": "tax_red", // bread
		"itm007": "tax_red", // milk
		"itm015": "tax_red", // crisps: was standard-rated
		"itm019": "tax_red", // chocolate
		"itm003": "tax_std", // bottled water: was zero-rated
		"itm005": "tax_std", // juice
		"itm001": "tax_std", // cola
		"itm036": "tax_std", // detergent
	} {
		if got := itemCode(db, id); got != want {
			t.Errorf("DE sample item %s on %s, want %s", id, got, want)
		}
	}

	gb := openStarterTaxDB(t)
	if err := NewDemoSeedRepo(gb).SeedDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
	red, _ := BuiltinStarterReducedTaxRateBP("GB")
	if _, err := NewCatalogRepo(gb).ApplyStarterTaxCodes(context.Background(), StarterTaxRates{Country: "GB", StandardBP: 2000, CountryStandardBP: 2000, HasCountryStandard: true, ReducedBP: red, HasReduced: true}, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
		t.Fatal(err)
	}
	if got := itemCode(gb, "itm009"); got != "tax_zero" {
		t.Errorf("UK sample butter must stay zero-rated, got %s", got)
	}
}

// qatarStarterRates reads the rates from the built-in QA row, as setup does:
// Qatar has no VAT (ut-docs#8894).
func qatarStarterRates(t *testing.T, db *sql.DB) StarterTaxRates {
	t.Helper()
	cs, ok, err := NewCountrySettingsRepo(db).Get(context.Background(), "QA")
	if err != nil || !ok || cs.TaxRateBP != 0 {
		t.Fatalf("QA country row = %+v ok=%v err=%v, want a 0 bp row", cs, ok, err)
	}
	std, hasStd := BuiltinStandardTaxRateBP("QA")
	red, hasRed := BuiltinStarterReducedTaxRateBP("QA")
	if !hasStd || std != 0 || hasRed {
		t.Fatalf("QA built-in rates: std=%d/%v reduced=%d/%v, want 0/true and no reduced", std, hasStd, red, hasRed)
	}
	return StarterTaxRates{Country: "QA", StandardBP: int(cs.TaxRateBP), CountryStandardBP: std, HasCountryStandard: hasStd}
}

func TestApplyStarterTaxCodes_ZeroRateCountry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sample     bool
		wantAudits int
	}{
		{"fresh till", false, 2},
		{"with sample catalogue", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openStarterTaxDB(t)
			ctx := context.Background()
			if tc.sample {
				if err := NewDemoSeedRepo(db).SeedDemoCatalogue(ctx); err != nil {
					t.Fatal(err)
				}
			}
			repo := NewCatalogRepo(db)
			want := qatarStarterRates(t, db)
			if _, err := repo.ApplyStarterTaxCodes(ctx, want, StarterTaxApply{OnlyIfNoSales: true, Reason: "setup"}); err != nil {
				t.Fatal(err)
			}
			if r := readTaxRow(t, db, "tax_std"); r.rate != 0 || !r.active {
				t.Errorf("tax_std = %+v, want 0 bp active", r)
			}
			if r := readTaxRow(t, db, "tax_red"); r.active {
				t.Errorf("tax_red = %+v, want inactive", r)
			}
			if r := readTaxRow(t, db, "tax_zero"); r.rate != 0 {
				t.Errorf("tax_zero = %+v, want 0 bp", r)
			}
			if tc.sample {
				if r := readTaxRow(t, db, "tax_demo_cafe"); r.rate != 0 || r.takeaway.Valid {
					t.Errorf("tax_demo_cafe = %+v, want 0 bp and no takeaway rate", r)
				}
			}
			var above int
			if err := db.QueryRow(`SELECT COUNT(*) FROM tax_codes WHERE is_active = 1 AND (rate_basis_points > 0 OR COALESCE(takeaway_rate_basis_points, 0) > 0)`).Scan(&above); err != nil || above != 0 {
				t.Errorf("active codes above 0 %% = %d (err %v), want none", above, err)
			}
			review, err := repo.StarterTaxCodeNeedsReview(ctx, want)
			if err != nil || len(review) != 0 {
				t.Errorf("review = %+v err=%v, want nothing listed", review, err)
			}
			var audits int
			if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'tax_code' AND action = 'starter_rates_applied'`).Scan(&audits); err != nil {
				t.Fatal(err)
			}
			if audits != tc.wantAudits {
				t.Errorf("audit rows = %d, want %d (one per changed code)", audits, tc.wantAudits)
			}
		})
	}
}
