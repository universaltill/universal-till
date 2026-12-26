package cloudsync

import (
	"context"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/allergens"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#8365: the snapshot tells the three states apart: null (not
// declared), [] (declared none) and a list, on items and on variants.
func TestSnapshotReportsAllergenStates(t *testing.T) {
	origData := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(origData) })
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testsupport.NewCatalogTestDB(t)
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"it-list", "it-none", "it-null"} {
		testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: id, SKU: id, Name: id, BasePrice: 100, IsActive: true})
		if _, err := db.Exec(`INSERT INTO item_variants (id, item_id, name, price) VALUES (?, ?, 'V', 100)`, "v-"+id, id); err != nil {
			t.Fatal(err)
		}
	}
	list, err := allergens.New([]string{"milk", "eggs"}, []string{"nuts"}, []string{"vegetarian"})
	if err != nil {
		t.Fatal(err)
	}
	none, _ := allergens.New(nil, nil, nil)
	repo := data.NewAllergenRepo(db)
	for id, d := range map[string]*allergens.Declaration{"it-list": list, "it-none": none} {
		for kind, rid := range map[string]string{data.AllergenItem: id, data.AllergenVariant: "v-" + id} {
			if _, err := repo.SetAs(context.Background(), "", kind, rid, nil, d); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := pushSnapshotIfChanged(context.Background(), testCfg(srv.URL), db, nil); err != nil {
		t.Fatal(err)
	}
	want := map[string][3]any{
		"it-list": {[]any{"eggs", "milk"}, []any{"nuts"}, []any{"vegetarian"}},
		"it-none": {[]any{}, []any{}, []any{}},
		"it-null": {nil, nil, nil},
	}
	check := func(id string, m map[string]any) {
		t.Helper()
		for i, k := range []string{"allergens", "may_contain", "dietary"} {
			got, present := m[k]
			if !present {
				t.Errorf("%s: %s is missing (reads as an older till)", id, k)
			} else if !reflect.DeepEqual(got, want[id][i]) {
				t.Errorf("%s: %s = %#v, want %#v", id, k, got, want[id][i])
			}
		}
	}
	for _, it := range cloud.snapshots[0]["items"].([]any) {
		m := it.(map[string]any)
		id := m["id"].(string)
		check(id, m)
		check(id, m["variants"].([]any)[0].(map[string]any))
	}
}

func TestDecodeSaveItemAllergens(t *testing.T) {
	const none, milk = `{"allergens":[],"may_contain":[],"dietary":[]}`, `{"allergens":["milk"],"may_contain":[],"dietary":[]}`
	p, msg := decodeSaveItem(payload{"id": "it"})
	if msg != "" || p.Allergens != nil {
		t.Fatalf("absent key must keep the declaration: %+v %q", p.Allergens, msg)
	}
	p, msg = decodeSaveItem(payload{"id": "it", "allergen_declaration": none, "allergen_declaration_seen": ""})
	if msg != "" || p.Allergens == nil || p.Allergens.Seen != nil || p.Allergens.Next.Encode() != none {
		t.Fatalf("got %+v %q", p.Allergens, msg)
	}
	p, msg = decodeSaveItem(payload{"id": "it", "allergen_declaration": "", "allergen_declaration_seen": milk})
	if msg != "" || p.Allergens == nil || p.Allergens.Next != nil || p.Allergens.Seen.Encode() != milk {
		t.Fatalf("got %+v %q", p.Allergens, msg)
	}
	for name, bad := range map[string]payload{
		"damaged":     {"id": "it", "allergen_declaration": `{"allergens":`, "allergen_declaration_seen": ""},
		"null":        {"id": "it", "allergen_declaration": nil, "allergen_declaration_seen": ""},
		"not a claim": {"id": "it", "allergen_declaration": `{"allergens":[],"dietary":["allergen_free"]}`, "allergen_declaration_seen": ""},
		"no seen":     {"id": "it", "allergen_declaration": none},
	} {
		if _, msg := decodeSaveItem(bad); msg == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}
