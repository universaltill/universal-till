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
	rg, err := rd.Regions(context.Background(), gb, "GB", "en")
	if err != nil || !rg.HasRegions || rg.Level != 1 || len(rg.Regions) != 2 || rg.Regions[0].Name != "England" {
		t.Fatalf("regions = %+v err=%v", rg, err)
	}
}

func TestRefReader_CitiesNarrowedByRegionAccentFoldedAndLikeEscaped(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	ctx := context.Background()
	all, _ := rd.Cities(ctx, gb, "GB", "en", "", "le", 8)
	if len(all) != 3 || all[0].Name != "Leeds" || all[0].Region != "England" || all[0].RegionCode != "ENG" {
		t.Fatalf("all = %+v", all)
	}
	sct, _ := rd.Cities(ctx, gb, "GB", "en", "SCT", "LE", 8)
	if len(sct) != 1 || sct[0].Name != "Leith" {
		t.Fatalf("narrowed = %+v", sct)
	}
	if none, _ := rd.Cities(ctx, gb, "GB", "en", "", "%", 8); len(none) != 0 {
		t.Fatalf("a literal %% matches nothing: %+v", none)
	}
}

// Opening the town box asks with nothing typed: the biggest towns of the region.
func TestRefReader_CitiesWithNothingTypedAreTheBiggest(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	ctx := context.Background()
	all, _ := rd.Cities(ctx, gb, "GB", "en", "", " ", 2)
	if len(all) != 2 || all[0].Name != "Leeds" || all[1].Name != "Leigh" {
		t.Fatalf("all = %+v", all)
	}
	if sct, _ := rd.Cities(ctx, gb, "GB", "en", "SCT", "", 8); len(sct) != 1 || sct[0].Name != "Leith" {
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

// "Not a place of this region" is only said when the pack says so: a row without
// a region does not say it, and a postcode of many places counts by all of them.
func TestRefReader_KnownNeverTakesALackOfDataForANo(t *testing.T) {
	fr := filepath.Join(t.TempDir(), "FR.db")
	stmts := []string{
		`INSERT INTO ref_admin VALUES ('FR',1,'A','Alpha','Alpha',''),('FR',1,'B','Beta','Beta','')`,
		`INSERT INTO ref_city VALUES (1,'FR','Sansregion','Sansregion','','','',0,0,10)`,
		`INSERT INTO ref_postcode VALUES ('FR','20000','Sansregion','','','','',0,0)`,
	}
	for _, place := range []string{"P1", "P2", "P3", "P4", "P5", "P6"} {
		stmts = append(stmts, `INSERT INTO ref_postcode VALUES ('FR','10000','`+place+`','Alpha','A','','',0,0)`)
	}
	stmts = append(stmts, `INSERT INTO ref_postcode VALUES ('FR','10000','P7','Beta','B','','',0,0)`)
	testsupport.BuildRefPack(t, fr, map[string]string{"schema_version": "1", "kind": "country", "country": "FR", "region_level": "1", "has_regions": "true", "postcode_scope": "full"}, stmts...)
	rd := NewRefReader()
	defer rd.Close()
	for _, c := range [][2]string{{"Sansregion", "20000"}, {"P7", "10000"}} {
		k, err := rd.Known(context.Background(), fr, "FR", "B", c[0], c[1])
		if err != nil || !k.City || !k.Postcode {
			t.Errorf("%v in Beta = %+v err=%v", c, k, err)
		}
	}
	if k, _ := rd.Known(context.Background(), fr, "FR", "B", "P1", ""); k.City {
		t.Error("P1 is a place of Alpha only")
	}
}

func TestRefReader_PostcodeFallsBackToOutwardAndNeverInventsRegion(t *testing.T) {
	_, gb, rd := refFixture(t)
	defer rd.Close()
	ps, scope, err := rd.Postcode(context.Background(), gb, "GB", "en", "ls1 4ap")
	if err != nil || scope != "outward" || len(ps) != 1 || ps[0].Place != "Leeds" || ps[0].Region != "England" || ps[0].RegionCode != "ENG" {
		t.Fatalf("places=%+v scope=%q err=%v", ps, scope, err)
	}
	if ps, _, _ := rd.Postcode(context.Background(), gb, "GB", "en", "ZZ9 9ZZ"); len(ps) != 0 {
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

// Packs with local names (ref_meta local_names): the shop's language when the
// country has it, else the main local name; any name finds the place. The same
// questions have the same answers in ut-cloud internal/refdata/localnames_test.go.
func TestRefReader_LocalNamesShownAndFoundByAnyName(t *testing.T) {
	ctx, dir, rd := context.Background(), t.TempDir(), NewRefReader()
	defer rd.Close()
	be, de := filepath.Join(dir, "BE.db"), filepath.Join(dir, "DE.db")
	meta := func(cc string) map[string]string {
		return map[string]string{"schema_version": "1", "kind": "country", "country": cc, "region_level": "1", "has_regions": "true", "postcode_scope": "full", "local_names": "1"}
	}
	testsupport.BuildRefPack(t, de, meta("DE"),
		`INSERT INTO ref_admin VALUES ('DE',1,'02','Bayern','Bavaria',''),('DE',1,'01','Baden','Baden','')`,
		`INSERT INTO ref_admin_name VALUES (1,'02','','','bayern'),(1,'02','','Bavaria','bavaria')`,
		`INSERT INTO ref_city VALUES (1,'DE','München','Munich','02','','',48.1,11.5,1260391),(2,'DE','Hof','Hof','02','','',50.3,11.9,45000)`,
		`INSERT INTO ref_city_name VALUES (1,'','','munchen'),(1,'','','muenchen')`,
		`INSERT INTO ref_postcode VALUES ('DE','80331','München','Bavaria','02','','',48.1,11.5)`)
	testsupport.BuildRefPack(t, be, meta("BE"),
		`INSERT INTO ref_admin VALUES ('BE',1,'WLG','Liège','Liege',''),('BE',1,'VAN','Antwerpen','Antwerpen','')`,
		`INSERT INTO ref_admin_name VALUES (1,'WLG','nl','Luik','luik'),(1,'VAN','fr','Anvers','anvers')`,
		`INSERT INTO ref_city VALUES (1,'BE','Liège','Liege','WLG','','',50.6,5.5,182597),(2,'BE','Antwerpen','Antwerpen','VAN','','',51.2,4.4,529247)`,
		`INSERT INTO ref_city_name VALUES (1,'nl','Luik','luik'),(2,'fr','Anvers','anvers'),(2,'','','antwerp')`,
		`INSERT INTO ref_postcode VALUES ('BE','4000','Liège','Wallonie','WLG','','',50.6,5.5)`)
	for _, c := range []struct{ path, cc, lang, typed, city, region string }{
		{de, "DE", "de-DE", "Mün", "München", "Bayern"}, {de, "DE", "de-DE", "Mun", "München", "Bayern"}, {de, "DE", "de", "muench", "München", "Bayern"}, {de, "DE", "en-GB", "Munich", "München", "Bayern"},
		{be, "BE", "nl-BE", "Liè", "Luik", "Luik"}, {be, "BE", "fr-BE", "luik", "Liège", "Liège"}, {be, "BE", "en-GB", "Antwerp", "Antwerpen", "Antwerpen"}, {be, "BE", "fr", "Antwerp", "Anvers", "Anvers"},
	} {
		got, err := rd.Cities(ctx, c.path, c.cc, c.lang, "", c.typed, 8)
		if err != nil || len(got) != 1 || got[0].Name != c.city || got[0].Region != c.region {
			t.Errorf("%s in %s, %q = %+v err=%v", c.cc, c.lang, c.typed, got, err)
		}
	}
	rg, err := rd.Regions(ctx, de, "DE", "de-DE")
	if err != nil || len(rg.Regions) != 2 || rg.Regions[1].Name != "Bayern" || len(rg.Regions[1].Also) != 1 || rg.Regions[1].Also[0] != "Bavaria" {
		t.Errorf("DE regions = %+v err=%v", rg, err)
	}
	if rg, _ = rd.Regions(ctx, be, "BE", "nl"); len(rg.Regions) != 2 || rg.Regions[1].Name != "Luik" || rg.Regions[1].Also[0] != "Liège" {
		t.Errorf("BE regions in Dutch = %+v", rg)
	}
	if ps, _, err := rd.Postcode(ctx, be, "BE", "nl", "4000"); err != nil || len(ps) != 1 || ps[0].Place != "Luik" || ps[0].Region != "Luik" {
		t.Errorf("4000 in Dutch = %+v err=%v", ps, err)
	}
	if ps, _, _ := rd.Postcode(ctx, de, "DE", "de", "80331"); len(ps) != 1 || ps[0].Region != "Bayern" {
		t.Errorf("80331 = %+v", ps)
	}
	if k, err := rd.Known(ctx, de, "DE", "02", "Muenchen", "80331"); err != nil || k != (RefKnown{City: true, Postcode: true, HasPostcodes: true}) {
		t.Errorf("known = %+v err=%v", k, err)
	}
	if k, _ := rd.Known(ctx, de, "DE", "01", "Munich", ""); k.City {
		t.Error("Munich is not in Baden")
	}
}

// The packs carry names folded by ut-cloud internal/data/refpack Fold: this
// list is the same as in its fold_test.go.
func TestFoldName(t *testing.T) {
	for in, want := range map[string]string{
		" München ": "munchen", "İstanbul": "istanbul", "Diyarbakır": "diyarbakir", "Łódź": "lodz", "Tromsø": "tromso", "Gießen": "giessen",
		"Đà Nẵng": "da nang", "تِهران": "تهران", "كرج": "کرج", "شيراز": "شیراز", "آمل": "امل", "اسپرینگ\u200cفیلد": "اسپرینگفیلد"} {
		if got := foldName(in); got != want {
			t.Errorf("foldName(%q) = %q, want %q", in, got, want)
		}
	}
}
