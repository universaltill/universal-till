package cloudsync

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/testsupport"
)

// The catalogue snapshot carries each item's tax code; "" is "no code", which
// the cloud must not mistake for an older till.
func TestSnapshotPushCarriesTheTaxCode(t *testing.T) {
	cloud := &fakeCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := testsupport.NewCatalogTestDB(t)
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"coded", "none"} {
		testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: id, SKU: id, Name: id, BasePrice: 100, IsActive: true})
	}
	if _, err := db.Exec(`UPDATE items SET tax_code_id = 'tc-1' WHERE id = 'coded'`); err != nil {
		t.Fatal(err)
	}
	if err := pushSnapshotIfChanged(context.Background(), testCfg(srv.URL), db, nil); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"coded": "tc-1", "none": ""}
	for _, it := range cloud.snapshots[0]["items"].([]any) {
		row := it.(map[string]any)
		if got, ok := row["tax_code_id"]; !ok || got != want[row["id"].(string)] {
			t.Errorf("%v: tax_code_id = %v (present %v)", row["id"], got, ok)
		}
	}
}
