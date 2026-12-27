package data

import (
	"context"
	"database/sql"
	"testing"

	"github.com/universaltill/universal-till/internal/data/seeddata"
)

// ut-docs#8988: since 1 January 2026 food eaten in is 7 % in Germany and only
// drinks stay at 19 % (§12 Abs. 2 Nr. 15 UStG). The sample sandwich must be
// 7 % eaten in and taken away; the sample latte stays 19 % eaten in and 7 %
// taken away (milk drink, Anlage 2 Nr. 35). Elsewhere nothing moves.
func TestStarterTaxCodes_GermanSampleFoodAndDrinks8988(t *testing.T) {
	type rates struct{ dineIn, takeaway int }
	of := func(t *testing.T, db *sql.DB, item string) rates {
		t.Helper()
		var r rates
		if err := db.QueryRow(`SELECT t.rate_basis_points, COALESCE(t.takeaway_rate_basis_points, t.rate_basis_points)
			FROM items i JOIN tax_codes t ON t.id = i.tax_code_id WHERE i.id = ?`, item).Scan(&r.dineIn, &r.takeaway); err != nil {
			t.Fatalf("%s: %v", item, err)
		}
		return r
	}
	seeded := func(t *testing.T) *sql.DB {
		t.Helper()
		db := openStarterTaxDB(t)
		if err := NewDemoSeedRepo(db).SeedDemoCatalogue(context.Background()); err != nil {
			t.Fatal(err)
		}
		return db
	}
	apply := func(t *testing.T, db *sql.DB, want StarterTaxRates) {
		t.Helper()
		if _, err := NewCatalogRepo(db).ApplyStarterTaxCodes(context.Background(), want, StarterTaxApply{OnlyIfNoSales: true}); err != nil {
			t.Fatal(err)
		}
	}
	de := deStarterRates(t)
	de.Country = "DE"

	t.Run("Germany", func(t *testing.T) {
		db := seeded(t)
		apply(t, db, de)
		for item, want := range map[string]rates{
			"itm052": {700, 700},   // sandwich
			"itm051": {1900, 700},  // latte
			"itm001": {1900, 1900}, // cola
			"itm013": {700, 700},   // croissants
		} {
			if got := of(t, db, item); got != want {
				t.Errorf("%s = %+v, want %+v", item, got, want)
			}
		}
		if n, err := NewCatalogRepo(db).PlanStarterSampleItems(context.Background(), de); err != nil || n != 0 {
			t.Errorf("still planned after the apply: %d %v", n, err)
		}
	})
	t.Run("a sample item the shop renamed is the shop's own", func(t *testing.T) {
		db := seeded(t)
		if _, err := db.Exec(`UPDATE items SET name = 'Hugo' WHERE id = 'itm052'`); err != nil {
			t.Fatal(err)
		}
		apply(t, db, de)
		if got := of(t, db, "itm052"); got != (rates{1900, 700}) {
			t.Errorf("renamed item = %+v, want its own code kept", got)
		}
		if n, err := NewCatalogRepo(db).PlanStarterSampleItems(context.Background(), de); err != nil || n != 0 {
			t.Errorf("the warning still counts it: %d %v", n, err)
		}
		if got, err := NewCatalogRepo(db).RenamedStarterSampleItems(context.Background(), de); err != nil || len(got) != 1 || got[0] != "Hugo" {
			t.Errorf("the page says nothing about it: %v %v", got, err)
		}
		// Not once the shop has given it another code, kept it as its own or switched it off.
		for _, set := range []string{"tax_code_id = 'tax_red'", "is_sample_data = 0", "is_active = 0"} {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`UPDATE items SET ` + set + ` WHERE id = 'itm052'`); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if got, err := NewCatalogRepo(db).RenamedStarterSampleItems(context.Background(), de); err != nil || len(got) != 0 {
				t.Errorf("%s: still listed: %v %v", set, got, err)
			}
			if _, err := db.Exec(`UPDATE items SET tax_code_id = 'tax_demo_cafe', is_sample_data = 1, is_active = 1 WHERE id = 'itm052'`); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("United Kingdom", func(t *testing.T) {
		db := seeded(t)
		red, _ := BuiltinStarterReducedTaxRateBP("GB")
		apply(t, db, StarterTaxRates{Country: "GB", StandardBP: 2000, CountryStandardBP: 2000, HasCountryStandard: true, ReducedBP: red, HasReduced: true})
		if got := of(t, db, "itm052"); got != (rates{2000, 500}) {
			t.Errorf("UK sandwich = %+v, want 20 / 5 as seeded", got)
		}
	})
}

// A misspelt name in the data file would quietly leave an item on the UK's code.
func TestDemoCountryTaxNamesMatchTheCatalogue8988(t *testing.T) {
	db := openStarterTaxDB(t)
	if err := NewDemoSeedRepo(db).SeedDemoCatalogue(context.Background()); err != nil {
		t.Fatal(err)
	}
	var total, matched int
	if err := db.QueryRow(seeddata.DemoCountryTaxCTE+`
SELECT COUNT(*), COUNT(i.id) FROM demo_country_tax m
LEFT JOIN items i ON i.id = m.item_id AND i.name = m.seeded_name AND i.tax_code_id = m.from_code`).Scan(&total, &matched); err != nil {
		t.Fatal(err)
	}
	if total == 0 || matched != total {
		t.Errorf("%d of %d rows match the sample catalogue", matched, total)
	}
}
