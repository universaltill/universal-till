package data

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/testsupport"
)

func refFixture(t *testing.T) (base, gb string, rd *RefReader) {
	dir := t.TempDir()
	base, gb = filepath.Join(dir, "base.db"), filepath.Join(dir, "GB.db")
	testsupport.BuildRefPack(t, base, map[string]string{"schema_version": "1", "kind": "base"},
		`INSERT INTO ref_country VALUES ('GB','GBR','United Kingdom','London','GBP','44','',1,2),('DE','DEU','Germany','Berlin','EUR','49','',1,1),('FR','FRA','France','Paris','EUR','33','',0,0)`,
		`INSERT INTO ref_country_name VALUES ('en','GB','United Kingdom'),('de','GB','Vereinigtes Königreich'),('de','DE','Deutschland'),('en','DE','Germany'),('en','FR','France')`)
	testsupport.BuildRefPack(t, gb, map[string]string{"schema_version": "1", "kind": "country", "country": "GB", "region_level": "1", "has_regions": "true", "postcode_scope": "outward"},
		`INSERT INTO ref_admin VALUES ('GB',1,'ENG','England','England',''),('GB',1,'SCT','Scotland','Scotland','')`,
		`INSERT INTO ref_city VALUES (1,'GB','Leeds','Leeds','ENG','','',53.8,-1.5,500000),(2,'GB','Leith','Leith','SCT','','',55.9,-3.1,20000),(3,'GB','Leigh','Leigh','ENG','','',53.5,-2.5,40000)`,
		`INSERT INTO ref_postcode VALUES ('GB','LS1','Leeds','England','ENG','','',53.8,-1.5),('GB','EH6','Leith','Scotland','SCT','','',55.9,-3.1)`)
	return base, gb, NewRefReader()
}

func TestRefReader_CountryNamesFallBackToLanguageThenEnglish(t *testing.T) {
	base, _, rd := refFixture(t)
	defer rd.Close()
	got, err := rd.CountryNames(context.Background(), base, "de-DE")
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, n := range got {
		m[n.Code] = n.Name
	}
	if m["GB"] != "Vereinigtes Königreich" || m["DE"] != "Deutschland" || m["FR"] != "France" {
		t.Fatalf("names = %v", m)
	}
}

func TestRefReader_RegionsFollowTheRegionLevelAndPackFlag(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	rg, err := rd.Regions(context.Background(), gb, "GB")
	if err != nil || !rg.HasRegions || rg.Level != 1 || len(rg.Regions) != 2 || rg.Regions[0].Name != "England" {
		t.Fatalf("regions = %+v err=%v", rg, err)
	}
}

func TestRefReader_CitiesNarrowedByRegionAccentFoldedAndLikeEscaped(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	ctx := context.Background()
	all, _ := rd.Cities(ctx, gb, "GB", "", "le", 8)
	if len(all) != 3 || all[0].Name != "Leeds" || all[0].Region != "England" || all[0].RegionCode != "ENG" {
		t.Fatalf("all = %+v", all)
	}
	sct, _ := rd.Cities(ctx, gb, "GB", "SCT", "LE", 8)
	if len(sct) != 1 || sct[0].Name != "Leith" {
		t.Fatalf("narrowed = %+v", sct)
	}
	if none, _ := rd.Cities(ctx, gb, "GB", "", "%", 8); len(none) != 0 {
		t.Fatalf("a literal %% matches nothing: %+v", none)
	}
}

// Opening the town box asks with nothing typed: the biggest towns of the region.
func TestRefReader_CitiesWithNothingTypedAreTheBiggest(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	ctx := context.Background()
	all, _ := rd.Cities(ctx, gb, "GB", "", " ", 2)
	if len(all) != 2 || all[0].Name != "Leeds" || all[1].Name != "Leigh" {
		t.Fatalf("all = %+v", all)
	}
	if sct, _ := rd.Cities(ctx, gb, "GB", "SCT", "", 8); len(sct) != 1 || sct[0].Name != "Leith" {
		t.Fatalf("SCT = %+v", sct)
	}
}

// Known tells whether a town and a postcode are of a country, or of one region of it.
func TestRefReader_KnownPlaces(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	for _, c := range []struct {
		region, city, postcode string
		want                   RefKnown
	}{
		{"", "leeds", "LS1 4AP", RefKnown{City: true, Postcode: true, HasPostcodes: true}},
		{"SCT", "Leeds", "LS1 4AP", RefKnown{HasPostcodes: true}},
		{"SCT", "Leith", "EH6 1AA", RefKnown{City: true, Postcode: true, HasPostcodes: true}},
		{"", "Lee", "80331", RefKnown{HasPostcodes: true}},
		{"", "", "", RefKnown{HasPostcodes: true}},
	} {
		got, err := rd.Known(context.Background(), gb, "GB", c.region, c.city, c.postcode)
		if err != nil || got != c.want {
			t.Errorf("%+v: got %+v err=%v", c, got, err)
		}
	}
}

func TestRefReader_PostcodeFallsBackToOutwardAndNeverInventsRegion(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	ps, scope, err := rd.Postcode(context.Background(), gb, "GB", "ls1 4ap")
	if err != nil || scope != "outward" || len(ps) != 1 || ps[0].Place != "Leeds" || ps[0].Region != "England" || ps[0].RegionCode != "ENG" {
		t.Fatalf("places=%+v scope=%q err=%v", ps, scope, err)
	}
	if ps, _, _ := rd.Postcode(context.Background(), gb, "GB", "ZZ9 9ZZ"); len(ps) != 0 {
		t.Fatalf("unknown postcode: %+v", ps)
	}
}

func TestAddressCountries_CurrentRowsOnlyMostUsedFirst(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE customer_address(id INTEGER PRIMARY KEY, country TEXT, valid_to TEXT)`,
		`INSERT INTO customer_address(country, valid_to) VALUES ('fr',NULL),('DE',NULL),('de',NULL),('PT','2026-01-01'),(NULL,NULL),('XYZ',NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := AddressCountries(context.Background(), db)
	if err != nil || len(got) != 2 || got[0] != "DE" || got[1] != "FR" {
		t.Fatalf("got %v err=%v", got, err)
	}
}

// Close closes every handle (test cleanup; production releases per file).
func (r *RefReader) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, h := range r.dbs {
		_ = h.db.Close()
		delete(r.dbs, k)
	}
}
