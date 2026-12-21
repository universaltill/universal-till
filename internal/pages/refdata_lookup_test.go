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
		`INSERT INTO ref_city VALUES (1,'GB','Leeds','Leeds','ENG','','',53.8,-1.5,500000),(2,'GB','Leith','Leith','SCT','','',55.9,-3.1,20000)`,
		`INSERT INTO ref_postcode VALUES ('GB','LS1','Leeds','England','ENG','','',53.8,-1.5)`)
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
	// No pack for the country: an empty answer, so every field stays free text.
	if d := get("kind=cities&country=FR&q=Par"); d["cities"] != nil || d["regions"] != nil {
		t.Fatalf("FR has no pack: %v", d)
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
