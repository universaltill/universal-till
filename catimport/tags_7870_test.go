package catimport

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/catimport/catalogrules"
)

// ut-docs#7870: the "tags" column of a catalogue file.

func TestCatalogImportTagsColumn(t *testing.T) {
	const file = "name,price,tags\n" +
		"Sun hat,9.99,Summer|Gifts\n" +
		"Mug,4.50,\n" +
		"Scarf,12.00, winter |Winter|| New  in \n"
	res, err := Parse(strings.NewReader(file), 2, nil, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(res.Items))
	}
	if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(res.Items[0].Tags, want) {
		t.Errorf("row 2 tags = %v, want %v", res.Items[0].Tags, want)
	}
	if res.Items[1].Tags != nil {
		t.Errorf("row 3 tags = %v, want nil (a blank cell states nothing)", res.Items[1].Tags)
	}
	// Trimmed, spaces collapsed, the repeat (by case) dropped keeping the
	// first spelling, the empty part ignored.
	if want := []string{"winter", "New in"}; !reflect.DeepEqual(res.Items[2].Tags, want) {
		t.Errorf("row 4 tags = %v, want %v", res.Items[2].Tags, want)
	}
	for i, it := range res.Items {
		if it.Issue != "" || len(it.TagIssues) != 0 {
			t.Errorf("item %d: issue %q, tag issues %v; want none", i, it.Issue, it.TagIssues)
		}
	}
}

func TestCatalogImportTagsColumnSynonyms(t *testing.T) {
	for _, header := range []string{"tags", "Tags", "tag", "Labels"} {
		res, err := Parse(strings.NewReader("name,price,"+header+"\nSun hat,9.99,Summer\n"), 2, nil, false)
		if err != nil {
			t.Fatalf("%s: Parse: %v", header, err)
		}
		if want := []string{"Summer"}; len(res.Items) != 1 || !reflect.DeepEqual(res.Items[0].Tags, want) {
			t.Errorf("header %q: items %+v, want one item tagged %v", header, res.Items, want)
		}
	}
}

func TestCatalogImportNoTagsColumnLeavesTagsNil(t *testing.T) {
	res, err := Parse(strings.NewReader("name,price\nSun hat,9.99\n"), 2, nil, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Items[0].Tags != nil || res.Items[0].TagIssues != nil {
		t.Errorf("tags = %v, issues = %v; want nil, nil", res.Items[0].Tags, res.Items[0].TagIssues)
	}
	row, ok := RowFor(res.Items[0])
	if !ok {
		t.Fatal("RowFor refused a plain row")
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"tags"`)) {
		t.Errorf("row JSON carries a tags key for a file without the column: %s", raw)
	}
}

func TestCatalogImportBadTagIsARowIssueNotABlockedRow(t *testing.T) {
	longTag := strings.Repeat("x", 41)
	res, err := Parse(strings.NewReader("name,price,tags\nSun hat,9.99,Summer|ut:abc|"+longTag+"|Gifts\n"), 2, nil, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	it := res.Items[0]
	if it.Issue != "" {
		t.Fatalf("Issue = %q, want none: a bad tag never blocks the row", it.Issue)
	}
	if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(it.Tags, want) {
		t.Errorf("tags = %v, want %v", it.Tags, want)
	}
	if len(it.TagIssues) != 2 {
		t.Fatalf("tag issues = %d, want 2", len(it.TagIssues))
	}
	if it.TagIssues[0].Label != "ut:abc" || !errors.Is(it.TagIssues[0].Err, catalogrules.ErrTagReserved) {
		t.Errorf("issue 0 = %+v, want ut:abc refused as reserved", it.TagIssues[0])
	}
	if it.TagIssues[1].Label != longTag || !errors.Is(it.TagIssues[1].Err, catalogrules.ErrTagTooLong) {
		t.Errorf("issue 1 = %+v, want the 41-character tag refused as too long", it.TagIssues[1])
	}
}

func TestCatalogImportTwentyFirstTagIsAnIssue(t *testing.T) {
	parts := make([]string, 0, 21)
	for i := 0; i < 21; i++ {
		parts = append(parts, "tag "+string(rune('a'+i)))
	}
	tags, issues := ParseTagsCell(strings.Join(parts, "|"))
	if len(tags) != catalogrules.MaxTagsPerItem {
		t.Errorf("kept %d tags, want %d", len(tags), catalogrules.MaxTagsPerItem)
	}
	if len(issues) != 1 || !errors.Is(issues[0].Err, catalogrules.ErrTagsTooMany) || issues[0].Label != "tag u" {
		t.Errorf("issues = %+v, want one ErrTagsTooMany for %q", issues, "tag u")
	}
}

// A cell a spreadsheet would run as a formula was defused on export with a
// leading apostrophe; reading it back gives the tag, not the apostrophe.
func TestParseTagsCellDefused(t *testing.T) {
	tags, issues := ParseTagsCell("'=Summer|Gifts")
	if want := []string{"=Summer", "Gifts"}; !reflect.DeepEqual(tags, want) || len(issues) != 0 {
		t.Errorf("tags = %v, issues = %v; want %v, none", tags, issues, want)
	}
}

// A Shopify products export has its own comma-separated "Tags" column. It
// is not our "tags" column and is never read as one.
func TestCatalogImportShopifyTagsColumnIgnored(t *testing.T) {
	const file = "Handle,Title,Type,Tags,Option1 Value,Variant SKU,Variant Price,Variant Barcode,Image Src\n" +
		"tee,Logo Tee,Shirts,\"summer, sale\",Default Title,TEE-1,10.00,,\n"
	res, err := Parse(strings.NewReader(file), 2, nil, false)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Format != FormatShopify {
		t.Fatalf("format = %q, want %q", res.Format, FormatShopify)
	}
	if len(res.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(res.Items))
	}
	if res.Items[0].Tags != nil || res.Items[0].TagIssues != nil {
		t.Errorf("tags = %v, issues = %v; want nil, nil for a Shopify file", res.Items[0].Tags, res.Items[0].TagIssues)
	}
}

func TestCatalogImportTagsColumnXLSX(t *testing.T) {
	raw := buildXLSX(t, [][]string{
		{"name", "price", "tags"},
		{"Sun hat", "9.99", "Summer|Gifts"},
		{"Mug", "4.50", ""},
	})
	res, err := ParseXLSX(bytes.NewReader(raw), int64(len(raw)), 2, nil, false)
	if err != nil {
		t.Fatalf("ParseXLSX: %v", err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(res.Items))
	}
	if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(res.Items[0].Tags, want) {
		t.Errorf("row 2 tags = %v, want %v", res.Items[0].Tags, want)
	}
	if res.Items[1].Tags != nil {
		t.Errorf("row 3 tags = %v, want nil", res.Items[1].Tags)
	}
}

func TestCatalogImportTagsColumnMappable(t *testing.T) {
	found := false
	for _, f := range MappableFields() {
		if f == "tags" {
			found = true
		}
	}
	if !found {
		t.Fatal(`MappableFields() has no "tags"`)
	}
	res, err := ParseMapped(strings.NewReader("name,price,Kennzeichen\nSun hat,9.99,Summer|Gifts\n"),
		Mapping{"tags": "Kennzeichen"}, 2, nil, false)
	if err != nil {
		t.Fatalf("ParseMapped: %v", err)
	}
	if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(res.Items[0].Tags, want) {
		t.Errorf("tags = %v, want %v", res.Items[0].Tags, want)
	}
}

func TestRowForCarriesTags(t *testing.T) {
	row, ok := RowFor(ImportItem{Name: "Sun hat", PriceMinor: 999, Tags: []string{"Summer", "Gifts"}})
	if !ok {
		t.Fatal("RowFor refused the row")
	}
	if want := []string{"Summer", "Gifts"}; !reflect.DeepEqual(row.Tags, want) {
		t.Errorf("row tags = %v, want %v", row.Tags, want)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"tags":["Summer","Gifts"]`)) {
		t.Errorf("row JSON = %s, want it to carry \"tags\":[\"Summer\",\"Gifts\"]", raw)
	}
}
