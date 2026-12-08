package pages

import (
	"encoding/csv"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/catimport"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7870: the "Tags" column of the catalogue export and import.

func TestCatalogCSVExportTags(t *testing.T) {
	rows := []data.ExportRow{
		{Name: "Sun hat", SKU: "SKU-1", PriceMinor: 999, Tags: []string{"Summer", "Gifts"}},
		{Name: "Mug", SKU: "SKU-2", PriceMinor: 450, Tags: []string{}},
		// A tag a spreadsheet would run as a formula is defused in the cell.
		{Name: "Scarf", SKU: "SKU-3", PriceMinor: 1200, Tags: []string{"=1+1", "Winter"}},
	}
	var b strings.Builder
	writeCatalogCSV(&b, rows, 2)
	recs, err := csv.NewReader(strings.NewReader(b.String())).ReadAll()
	if err != nil {
		t.Fatalf("read the export back: %v", err)
	}
	col := -1
	for i, h := range recs[0] {
		if h == "Tags" {
			col = i
		}
	}
	if col != len(recs[0])-1 {
		t.Fatalf("header = %v, want Tags as the last column", recs[0])
	}
	for i, want := range []string{"Summer|Gifts", "", "'=1+1|Winter"} {
		if got := recs[i+1][col]; got != want {
			t.Errorf("row %d Tags cell = %q, want %q", i+2, got, want)
		}
	}

	// And back through our own importer: the same tags, the defuse off.
	res, err := catimport.Parse(strings.NewReader(b.String()), 2, data.DefaultEnabledBarcodeSymbologyIDs(), false)
	if err != nil {
		t.Fatalf("parse the export: %v", err)
	}
	if len(res.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(res.Items))
	}
	if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(res.Items[0].Tags, want) {
		t.Errorf("Sun hat tags = %v, want %v", res.Items[0].Tags, want)
	}
	if res.Items[1].Tags != nil {
		t.Errorf("Mug tags = %v, want nil", res.Items[1].Tags)
	}
	if want := []string{"=1+1", "Winter"}; !reflect.DeepEqual(res.Items[2].Tags, want) {
		t.Errorf("Scarf tags = %v, want %v", res.Items[2].Tags, want)
	}
}

func importedTags(t *testing.T, dp *common.Deps, sku string) []string {
	t.Helper()
	var id string
	if err := dp.Db.QueryRow(`SELECT id FROM items WHERE sku = ?`, sku).Scan(&id); err != nil {
		t.Fatalf("item %s: %v", sku, err)
	}
	tags, err := data.NewCatalogRepo(dp.Db).ItemTagsFor(t.Context(), id)
	if err != nil {
		t.Fatalf("tags of %s: %v", sku, err)
	}
	return tags
}

func TestImport_TagsColumnSetsItemTags(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newImportTestDeps(t)
	commitReorderCSV(t, dp, "Name,SKU,Price,Tags\n"+
		"Sun hat,TG-1,9.99,Summer|Gifts\n"+
		"Mug,TG-2,4.50,\n"+
		"Scarf,TG-3,12.00,summer|Winter\n")
	if got, want := importedTags(t, dp, "TG-1"), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("TG-1 tags = %v, want %v", got, want)
	}
	if got := importedTags(t, dp, "TG-2"); len(got) != 0 {
		t.Errorf("TG-2 tags = %v, want none", got)
	}
	// "summer" is the shop's "Summer": one tag, its first spelling.
	if got, want := importedTags(t, dp, "TG-3"), []string{"Summer", "Winter"}; !reflect.DeepEqual(got, want) {
		t.Errorf("TG-3 tags = %v, want %v", got, want)
	}
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM tags`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("the shop has %d tags, want 3 (Summer, Gifts, Winter)", n)
	}
}

// A tag the rules refuse is left out and named on the row; the item and
// its other tags still import.
func TestImport_BadTagWarnsAndRowStillImports(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newImportTestDeps(t)
	body := commitReorderCSV(t, dp, "Name,SKU,Price,Tags\n"+
		"Sun hat,TG-1,9.99,Summer|ut:forged|Gifts\n")
	if got, want := importedTags(t, dp, "TG-1"), []string{"Summer", "Gifts"}; !reflect.DeepEqual(got, want) {
		t.Errorf("TG-1 tags = %v, want %v", got, want)
	}
	const want = `tag “ut:forged” skipped: Tags cannot start with &quot;ut:&quot;.`
	if !strings.Contains(body, want) {
		t.Errorf("the result does not carry the warning %q: %s", want, body)
	}
}

// A file without the column changes no tags (the importer only ever adds),
// and a Shopify file's own Tags column is not ours.
func TestImportWithoutTagsColumnWritesNoTags(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newImportTestDeps(t)
	commitReorderCSV(t, dp, "Name,SKU,Price\nSun hat,TG-1,9.99\n")
	if got := importedTags(t, dp, "TG-1"); len(got) != 0 {
		t.Errorf("TG-1 tags = %v, want none", got)
	}
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM tags`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the shop has %d tags, want 0", n)
	}
}

func TestTagSkippedWarningWording(t *testing.T) {
	chdirRoot(t)
	T := func(key string) string { return httpx.T("en", key) }
	cases := []struct{ code, want string }{
		{data.TagCodeTooLong, "tag “x” skipped: A tag can be 40 characters at most."},
		{data.TagCodeBadChar, "tag “x” skipped: Tags cannot contain commas or vertical bars."},
		{data.TagCodeEmpty, "tag “x” skipped: Tags cannot contain commas or vertical bars."},
		{data.TagCodeReserved, `tag “x” skipped: Tags cannot start with "ut:".`},
		{data.TagCodeTooMany, "tag “x” skipped: 20 tags at most"},
		{data.TagCodeVocabFull, "tag “x” skipped: This shop already has 500 different tags. Reuse an existing one."},
	}
	for _, tc := range cases {
		if got := tagSkippedWarning(T, "en", "x", tc.code); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.code, got, tc.want)
		}
	}
	// What made a label refused never reaches the screen.
	if got, want := tagSkippedWarning(T, "en", "a\u202eb\nc", data.TagCodeBadChar),
		"tag “a?b?c” skipped: Tags cannot contain commas or vertical bars."; got != want {
		t.Errorf("unsafe label: %q, want %q", got, want)
	}
}
