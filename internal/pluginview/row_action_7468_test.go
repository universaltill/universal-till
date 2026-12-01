package pluginview

import (
	"strings"
	"testing"
)

// ut-docs#7468: a table's one row action (row_action + row_keys).

func rowTable(extra string) string {
	return `{"type":"table","columns":[{"label":{"literal":"Register"},"kind":"text"}],"rows":[["Front"],["Back"]]` + extra + `}`
}

const goodRowAction = `"row_action":{"action":"decommission","label":{"literal":"Decommission"},"style":"danger","confirm":{"literal":"Decommission this register?"}},"row_keys":["r1",null]`

func TestDecodeViewAnswer_RowAction_7468(t *testing.T) {
	for name, extra := range map[string]string{
		"danger with confirm and a null key": "," + goodRowAction,
		"secondary, no confirm":              `,"row_action":{"action":"open","label":{"literal":"Open"},"style":"secondary"},"row_keys":["a.b-c_1","r2"]`,
		"default style":                      `,"row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["a","b"]`,
		"confirm on a non-danger action":     `,"row_action":{"action":"open","label":{"literal":"Open"},"confirm":{"literal":"Sure?"}},"row_keys":["a","b"]`,
	} {
		d, err := DecodeViewAnswer([]byte(doc(rowTable(extra))), testCtx)
		if err != nil {
			t.Errorf("%s: refused: %v", name, err)
			continue
		}
		if d.Components[0].Table.RowAction == nil {
			t.Errorf("%s: row_action not decoded", name)
		}
	}
}

func TestDecodeViewAnswer_RowActionRefusals_7468(t *testing.T) {
	long := strings.Repeat("k", 65)
	cases := []struct{ name, extra, want string }{
		{"row_action without row_keys", `,"row_action":{"action":"open","label":{"literal":"Open"}}`, "row_keys"},
		{"row_keys without row_action", `,"row_keys":["a","b"]`, "row_action"},
		{"too few keys", `,"row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["a"]`, "row_keys"},
		{"too many keys", `,"row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["a","b","c"]`, "row_keys"},
		{"key with a space", `,"row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["a b","c"]`, "row key"},
		{"key of 65 bytes", `,"row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["` + long + `","c"]`, "row key"},
		{"empty key", `,"row_action":{"action":"open","label":{"literal":"Open"}},"row_keys":["","c"]`, "row key"},
		{"primary style", `,"row_action":{"action":"open","label":{"literal":"Open"},"style":"primary"},"row_keys":["a","b"]`, "style"},
		{"danger without confirm", `,"row_action":{"action":"open","label":{"literal":"Open"},"style":"danger"},"row_keys":["a","b"]`, "confirm"},
		{"bad action name", `,"row_action":{"action":"Open Now","label":{"literal":"Open"}},"row_keys":["a","b"]`, "action"},
		{"unknown field in row_action", `,"row_action":{"action":"open","label":{"literal":"Open"},"url":"/x"},"row_keys":["a","b"]`, "unknown field"},
		{"foreign label key", `,"row_action":{"action":"open","label":{"key":"nav.home"}},"row_keys":["a","b"]`, "own locale bundle"},
	}
	for _, c := range cases {
		_, err := DecodeViewAnswer([]byte(doc(rowTable(c.extra))), testCtx)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %q does not contain %q", c.name, err, c.want)
		}
	}
}

// Seams never draw a row action (a table in the restricted seams is refused
// already; the sell overlay allows tables, but not this).
func TestDecodeViewAnswer_RowActionRefusedInSeams_7468(t *testing.T) {
	for _, seam := range []Seam{SeamSellIdentify, SeamSellOverlay} {
		ctx := testCtx
		ctx.Seam = seam
		ctx.ViewSales = true
		if _, err := DecodeViewAnswer([]byte(doc(rowTable(","+goodRowAction))), ctx); err == nil {
			t.Errorf("seam %s: a row action was accepted", seam)
		}
	}
}

// A table with no row action prepares exactly as before.
func TestPrepare_TableWithoutRowActionUnchanged_7468(t *testing.T) {
	d, err := DecodeViewAnswer([]byte(doc(rowTable(""))), testCtx)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Prepare("en").Components[0]
	if c.RowAction != nil || len(c.Rows) != 2 || len(c.RowKeys) != 0 || len(c.RowNames) != 0 {
		t.Fatalf("table without a row action prepared with row action data: %+v", c)
	}
}

func TestPrepare_RowActionKeysAndName_7468(t *testing.T) {
	loadI18n(t) // the accessible name is core's plugin.view.row_action_name
	d, err := DecodeViewAnswer([]byte(doc(rowTable(","+goodRowAction))), testCtx)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Prepare("en").Components[0]
	if c.RowAction == nil || c.RowAction.Action != "decommission" || c.RowAction.Style != "danger" || c.RowAction.Confirm != "Decommission this register?" {
		t.Fatalf("row action = %+v", c.RowAction)
	}
	if len(c.RowKeys) != 2 || c.RowKeys[0] != "r1" || c.RowKeys[1] != "" {
		t.Fatalf("row keys = %q, %q, want r1 and empty (no button)", c.RowKeys[0], c.RowKeys[1])
	}
	if got := c.RowNames[0]; got != "Decommission: Front" {
		t.Fatalf("accessible name = %q, want %q", got, "Decommission: Front")
	}
}
