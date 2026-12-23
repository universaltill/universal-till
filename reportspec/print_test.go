package reportspec

import (
	"errors"
	"strings"
	"testing"
)

// ut-docs#7947 (printing): a definition's header says how the report may be
// printed: "receipt" (the till's receipt printer) and/or "a4". Absent = not
// printable.
func printDef(print []string, measures, groupBy []string) Definition {
	return Definition{ID: "p", Version: 1, Title: "P", Plans: "all", CatalogueVersion: 1, Print: print,
		Spec: Spec{Dataset: "sales", Measures: measures, GroupBy: groupBy, Window: WindowSpec{Preset: "today"},
			Limit: 50, Chart: "table"}}
}

func TestDefinitionPrint_Validate(t *testing.T) {
	ok := [][]string{nil, {}, {"a4"}, {"receipt"}, {"receipt", "a4"}, {"a4", "receipt"}}
	for _, p := range ok {
		if err := printDef(p, []string{"net_sales_minor", "sales_count"}, []string{"day"}).Validate(); err != nil {
			t.Errorf("print %v: %v", p, err)
		}
	}
	for _, p := range [][]string{{"pdf"}, {"A4"}, {""}, {"a4", "a4"}, {"receipt", "a4", "receipt"}} {
		err := printDef(p, []string{"net_sales_minor"}, []string{"day"}).Validate()
		if !errors.Is(err, ErrInvalidSpec) || !strings.Contains(err.Error(), "print") {
			t.Errorf("print %v must be refused naming print, got %v", p, err)
		}
	}
}

// A receipt is one narrow column of paper: the report may group by at most
// one dimension and show at most ReceiptMaxMeasures figures. A4 has no such
// rule. The refusal is a plain sentence.
func TestDefinitionPrint_ReceiptMustFit(t *testing.T) {
	five := []string{"net_sales_minor", "sales_count", "avg_sale_minor", "refund_count", "void_count"}
	if len(five) != ReceiptMaxMeasures+1 {
		t.Fatalf("ReceiptMaxMeasures = %d; fix the fixture", ReceiptMaxMeasures)
	}
	err := printDef([]string{"receipt"}, five, []string{"day"}).Validate()
	if !errors.Is(err, ErrInvalidSpec) || !strings.Contains(err.Error(), "receipt") || !strings.Contains(err.Error(), "4 measures") {
		t.Errorf("five measures on a receipt: %v", err)
	}
	err = printDef([]string{"a4", "receipt"}, []string{"net_sales_minor"}, []string{"day", "till"}).Validate()
	if !errors.Is(err, ErrInvalidSpec) || !strings.Contains(err.Error(), "receipt") || !strings.Contains(err.Error(), "group") {
		t.Errorf("two groupings on a receipt: %v", err)
	}
	if err := printDef([]string{"a4"}, five, []string{"day", "till"}).Validate(); err != nil {
		t.Errorf("a4 has no width rule: %v", err)
	}
	if err := printDef([]string{"receipt"}, five[:4], []string{"day"}).Validate(); err != nil {
		t.Errorf("four measures by one dimension fits a receipt: %v", err)
	}
	// Totals only (no grouping) print one figure per line, however many.
	if err := printDef([]string{"receipt"}, five, nil).Validate(); err != nil {
		t.Errorf("totals only fits a receipt: %v", err)
	}
}

func TestDefinitionPrint_RoundTripAndStyles(t *testing.T) {
	d := printDef([]string{"receipt", "a4"}, []string{"net_sales_minor"}, []string{"day"})
	raw, err := CanonicalDefinition(d)
	if err != nil || !strings.Contains(string(raw), `"print":["receipt","a4"]`) {
		t.Fatalf("canonical %s err %v", raw, err)
	}
	back, err := DecodeDefinition(raw)
	if err != nil || !back.Prints(PrintReceipt) || !back.Prints(PrintA4) {
		t.Fatalf("decoded %+v err %v", back, err)
	}
	// A definition that says nothing keeps its bytes (no "print" key) and is
	// not printable.
	d.Print = nil
	raw, _ = CanonicalDefinition(d)
	if strings.Contains(string(raw), "print") || d.Prints(PrintA4) {
		t.Fatalf("an unprintable definition: %s", raw)
	}
	cfg, err := EntryConfig(printDef([]string{"a4"}, []string{"net_sales_minor"}, []string{"day"}))
	if err != nil {
		t.Fatal(err)
	}
	if def := cfg[PluginConfigKey].(map[string]any); len(def["print"].([]any)) != 1 {
		t.Fatalf("a report plugin entry must carry print: %v", def)
	}
	// What a spec can be printed as, for a source that has no stated choice.
	s := d.Spec
	if got := PrintStylesFor(s); len(got) != 2 || got[0] != PrintReceipt || got[1] != PrintA4 {
		t.Errorf("PrintStylesFor(narrow) = %v", got)
	}
	s.GroupBy = []string{"day", "till"}
	if got := PrintStylesFor(s); len(got) != 1 || got[0] != PrintA4 {
		t.Errorf("PrintStylesFor(wide) = %v", got)
	}
}

// Every built-in says how it prints, and what it says is valid.
func TestBuiltin_PrintStyles(t *testing.T) {
	want := map[string]string{
		"sales_summary": "receipt,a4", "sales_by_staff": "receipt,a4", "sales_by_payment_method": "receipt,a4",
		"sales_by_hour": "receipt,a4", "top_items": "receipt,a4", "sales_by_category": "receipt,a4",
		"sales_over_time": "a4", "refunds_and_voids": "a4", "stock_low": "a4", "stock_value_by_category": "a4",
	}
	for _, b := range Builtin() {
		got := strings.Join(b.Print, ",")
		if got == "" {
			t.Errorf("built-in %s does not say how it prints", b.ID)
		}
		if w, ok := want[b.ID]; ok && got != w {
			t.Errorf("built-in %s prints %q, want %q", b.ID, got, w)
		}
		if err := ValidPrint(b.Print, b.Spec); err != nil {
			t.Errorf("built-in %s: %v", b.ID, err)
		}
	}
}
