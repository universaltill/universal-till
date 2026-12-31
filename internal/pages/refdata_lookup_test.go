package pages

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/refdata"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// freshDataDir points the till's data root at an empty temp dir for this test.
func freshDataDir(t *testing.T) {
	t.Helper()
	old := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(old) })
}

// installRefPacks puts a tiny base pack and a GB pack into this test's data dir
// (the same files the background download installs).
func installRefPacks(t *testing.T) {
	t.Helper()
	freshDataDir(t)
	st := refdata.SharedStore()
	dir := filepath.Join(st.Dir, "dl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	build := func(id string, meta map[string]string, stmts ...string) {
		p := filepath.Join(dir, id+".tmp")
		testsupport.BuildRefPack(t, p, meta, stmts...)
		if err := st.Install(id, p, refdata.Pack{ID: id, SHA256: "x", Size: 1}, "v1", time.Now(), ""); err != nil {
			t.Fatal(err)
		}
	}
	build("base", map[string]string{"schema_version": "1", "kind": "base"},
		`INSERT INTO ref_country VALUES ('GB','GBR','United Kingdom','London','GBP','44','',1,1),('FR','FRA','France','Paris','EUR','33','',0,0)`,
		`INSERT INTO ref_country_name VALUES ('en','GB','United Kingdom'),('en','FR','France')`)
	build("GB", map[string]string{"schema_version": "1", "kind": "country", "country": "GB", "region_level": "1", "has_regions": "true", "postcode_scope": "outward"},
		`INSERT INTO ref_admin VALUES ('GB',1,'ENG','England','England',''),('GB',1,'SCT','Scotland','Scotland','')`,
		`INSERT INTO ref_city VALUES (1,'GB','Leeds','Leeds','ENG','','',53.8,-1.5,500000),(2,'GB','Leith','Leith','SCT','','',55.9,-3.1,20000),(3,'GB','Löwick','Loewick','ENG','','',55.6,-1.9,900)`,
		`INSERT INTO ref_postcode VALUES ('GB','LS1','Leeds','England','ENG','','',53.8,-1.5)`)
	build("DE", map[string]string{"schema_version": "1", "kind": "country", "country": "DE", "region_level": "1", "has_regions": "true", "postcode_scope": "full", "local_names": "1"},
		`INSERT INTO ref_admin VALUES ('DE',1,'02','Bayern','Bavaria','')`,
		`INSERT INTO ref_admin_name VALUES (1,'02','','Bavaria','bavaria')`,
		`INSERT INTO ref_city VALUES (11,'DE','München','Munich','02','','',48.1,11.5,1260391)`,
		`INSERT INTO ref_city_name VALUES (11,'nl','Munchen-nl','munchen-nl')`)
	_ = st.Update(func(s *refdata.State) {
		s.Manifest = &refdata.Manifest{Attribution: "Place data: GeoNames (CC BY 4.0)"}
	})
}

func TestRefdataLookup_RegionsCitiesPostcodeFromInstalledPacks(t *testing.T) {
	mux, dp := customersRig(t)
	registerRefdataLookup(mux, dp)
	installRefPacks(t)
	get := func(q string) map[string]any {
		rec := custDo(mux, http.MethodGet, "/ui/refdata/lookup?"+q, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s -> %d", q, rec.Code)
		}
		var env struct{ Data map[string]any }
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		return env.Data
	}
	if d := get("kind=regions&country=GB"); len(d["regions"].([]any)) != 2 || d["attribution"] != "Place data: GeoNames (CC BY 4.0)" {
		t.Fatalf("regions = %v", d)
	}
	if d := get("kind=cities&country=GB&region=SCT&q=Le"); len(d["cities"].([]any)) != 1 || d["cities"].([]any)[0].(map[string]any)["name"] != "Leith" {
		t.Fatalf("cities = %v", d)
	}
	if d := get("kind=postcode&country=GB&q=LS1+4AP"); d["places"].([]any)[0].(map[string]any)["place"] != "Leeds" {
		t.Fatalf("postcode = %v", d)
	}
	// Local names (ut-docs#8845): the form learns a region's other names, to find it by them.
	if r := get("kind=regions&country=DE")["regions"].([]any)[0].(map[string]any); r["name"] != "Bayern" || r["also"].([]any)[0] != "Bavaria" {
		t.Fatalf("DE regions = %v", r)
	}
	httpx.SetDefaultLocale("nl-BE") // the shop's language, not the viewer's
	d := get("kind=cities&country=DE&q=munich")
	httpx.SetDefaultLocale("en")
	if c := d["cities"].([]any)[0].(map[string]any); c["name"] != "Munchen-nl" || c["region"] != "Bayern" {
		t.Fatalf("DE cities = %v", c)
	}
	// GeoNames writes ö as "oe" in its ASCII names (Köln = Koeln): the name as people type it counts too.
	for _, q := range []string{"Löw", "loew", "l%C3%B6w"} {
		if d := get("kind=cities&country=GB&q=" + q); d["cities"] == nil || d["cities"].([]any)[0].(map[string]any)["name"] != "Löwick" {
			t.Errorf("cities %q = %v", q, d)
		}
	}
	if d := get("kind=cities&country=GB&region=ENG&q="); len(d["cities"].([]any)) != 2 || d["cities"].([]any)[0].(map[string]any)["name"] != "Leeds" {
		t.Fatalf("cities with nothing typed = %v", d)
	}
	if d := get("kind=cities&country=GB&q=l"); len(d["cities"].([]any)) != 3 {
		t.Fatalf("cities for one letter = %v", d)
	}
	if k, _ := get("kind=known&country=GB&region=SCT&city=Leeds&postcode=LS1")["known"].(map[string]any); k == nil || k["city"] != false || k["postcode"] != false || k["postcodes"] != true {
		t.Fatalf("known in Scotland = %v", k)
	}
	if d := get("kind=known&country=FR&city=Leeds"); d["known"] != nil {
		t.Fatalf("no pack, nothing is known: %v", d)
	}
	// The form must tell "no regions" from "no data": it empties nothing without data.
	if gb, fr := get("kind=regions&country=GB"), get("kind=regions&country=FR"); gb["pack"] != true || fr["pack"] != nil {
		t.Fatalf("pack: GB %v, FR %v", gb["pack"], fr["pack"])
	}
	// No pack for the country: an empty answer, so every field stays free text.
	if d := get("kind=cities&country=FR&q=Par"); d["cities"] != nil || d["regions"] != nil {
		t.Fatalf("FR has no pack: %v", d)
	}
}

// Legal record 2026-12-12 (L2, L5): the credit of a list is the one its own pack
// carries, whatever it says, and the About pages show the line word for word, with
// the CLDR licence that came with the names. UK postcodes are not shipped
// (ut-docs#8845), so the About page has no Royal Mail line.
func TestRefdataCredits_ComeFromThePackAndAreShownWordForWord(t *testing.T) {
	const own = "A line only this pack carries."
	const credit = "Place and postcode data: GeoNames (geonames.org), CC BY 4.0 (creativecommons.org/licenses/by/4.0/), filtered and reformatted by Universal Till, provided as is without warranty. Country names: Unicode CLDR."
	mux, dp := customersRig(t)
	registerRefdataLookup(mux, dp)
	registerAbout(mux, dp)
	page := func(path string) string {
		rec := custDo(mux, http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s -> %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	freshDataDir(t)
	if strings.Contains(page("/about"), "Unicode, Inc.") {
		t.Error("no names installed: About must not make up a Unicode copyright line")
	}
	if strings.Contains(page("/about/licences"), "UNICODE LICENSE V3") {
		t.Fatal("no names installed, no licence of them")
	}
	installRefPacks(t)
	st := refdata.SharedStore()
	for id, meta := range map[string]map[string]string{
		"base": {"schema_version": "1", "kind": "base", "attribution": credit, "cldr_license": "UNICODE LICENSE V3\n\nCopyright © 2001–2026 Unicode, Inc.\n\nsample <text>"},
		"GB":   {"schema_version": "1", "kind": "country", "country": "GB", "attribution": credit + " " + own},
	} {
		p := filepath.Join(st.Dir, "dl", id+".tmp")
		testsupport.BuildRefPack(t, p, meta)
		refdata.Reader().Release(st.PackPath(id))
		if err := st.Install(id, p, refdata.Pack{ID: id, SHA256: "y", Size: 1}, "v2", time.Now(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if b := page("/ui/refdata/lookup?kind=regions&country=GB"); !strings.Contains(b, credit+" "+own) {
		t.Errorf("GB answer lacks its pack's credit: %s", b)
	}
	about := page("/about")
	if !strings.Contains(about, credit) || strings.Contains(about, "Royal Mail") {
		t.Error("About must show the GeoNames and CLDR credit and no Royal Mail line")
	}
	if !strings.Contains(about, "Copyright © 2001–2026 Unicode, Inc.") || strings.Contains(about, "1991-Present") {
		t.Error("the Unicode copyright line must be the one of the installed licence")
	}
	if b := page("/about/licences"); !strings.Contains(b, "UNICODE LICENSE V3") || !strings.Contains(b, "sample &lt;text&gt;") {
		t.Error("the licences page lacks the CLDR licence of the installed names")
	}
	if form := page("/customers/c-pat/addresses/new"); !strings.Contains(form, "data-ref-attr") {
		t.Error("the address form has no place for the credit line")
	}
}

func TestAddressForm_CountryIsBuiltInListUntilBasePackArrives_ThenPackNames(t *testing.T) {
	mux, dp := customersRig(t)
	freshDataDir(t)
	setSetting(t, dp, "store.country", "GB")
	page := custDo(mux, http.MethodGet, "/customers/c-pat/addresses/new", nil, nil).Body.String()
	// Owner 2026-12-13: never a bare two-letter box. Until the base pack
	// arrives the dropdown uses the built-in list (httpx countryList fallback).
	if !strings.Contains(page, "data-country-pick") || !strings.Contains(page, `value="United Kingdom"`) || !strings.Contains(page, `data-code="FR" data-name="France"`) {
		t.Fatal("without the base pack the country is still the searchable built-in list")
	}
	installRefPacks(t)
	page = custDo(mux, http.MethodGet, "/customers/c-pat/addresses/new", nil, nil).Body.String()
	for _, want := range []string{"data-country-pick", `value="United Kingdom"`, `data-code="FR" data-name="France"`, `data-ref="/ui/refdata/lookup"`} {
		if !strings.Contains(page, want) {
			t.Errorf("with the base pack the form lacks %q", want)
		}
	}
	_ = url.Values{}
}

func TestRecentChanges_ListsWhatTheTillKeeps(t *testing.T) {
	if time.Duration(recentChangesDays)*24*time.Hour != data.ChangeLogRetention {
		t.Fatalf("the page lists %d days but the till keeps %v", recentChangesDays, data.ChangeLogRetention)
	}
}
