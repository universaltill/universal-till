package pages

import (
	"encoding/json"
	"testing"
)

// Low stock in my. (ut-docs#8963, #3389): the till's own list.
func TestLowStockReport8963(t *testing.T) {
	d := newCloudSyncTestDeps(t)
	saleScreenItem(t, d, "it-low", "Beans", "B1")
	saleScreenItem(t, d, "it-unset", "Cups", "C1")
	if _, err := d.Db.Exec(`UPDATE items SET reorder_level = 5 WHERE id = 'it-low'`); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(remoteLowStockReport(t.Context(), d))
	if want := `{"total":1,"items":[{"item_id":"it-low","name":"Beans","location":"","quantity":0,"reorder_level":5}]}`; err != nil || string(b) != want {
		t.Fatalf("%s %v, want %s", b, err, want)
	}
}
