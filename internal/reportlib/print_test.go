package reportlib

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/reportspec"
)

// ut-docs#7947 (printing): how a report may be printed is part of its
// definition and survives the till's store, for a packed template and for a
// shop report from the feed. A definition that says nothing is not printable.
func TestList_CarriesHowAReportPrints(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	withPrint := strings.Replace(string(feedDef("own_printable", 1, "local_plus")), `"catalogue_version":1,`, `"catalogue_version":1,"print":["a4"],`, 1)
	rows := []data.ReportDefinition{}
	for _, def := range [][]byte{[]byte(withPrint), feedDef("own_plain", 1, "local_plus")} {
		row, err := entryRow(shopEntry(def))
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if err := r.lib.Defs.ReplaceShop(ctx, rows); err != nil {
		t.Fatal(err)
	}
	r.setPlan(t, "local_plus")
	r.seedStaffDay(t)
	entries, err := r.lib.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range entries {
		got[e.Key()] = strings.Join(e.Def.Print, ",")
	}
	for key, want := range map[string]string{
		"builtin:sales_summary": "receipt,a4", "builtin:sales_by_staff": "receipt,a4", "builtin:stock_low": "a4",
		"shop:own_printable": "a4", "shop:own_plain": "",
	} {
		if g, ok := got[key]; !ok || g != want {
			t.Errorf("%s prints %q (listed %v), want %q", key, g, ok, want)
		}
	}
	// A stored print value the catalogue does not know hides nothing and
	// prints nothing: the row is not trusted.
	r.exec(t, `UPDATE report_definitions SET print = '["fax"]' WHERE id = 'own_printable'`)
	entries, _ = r.lib.List(ctx)
	for _, e := range entries {
		if e.Key() == "shop:own_printable" && (e.Def.Prints(reportspec.PrintA4) || e.Def.Prints("fax")) {
			t.Errorf("an unknown stored print value is offered: %v", e.Def.Print)
		}
	}
}
