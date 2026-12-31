package pages

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A stock count like "1,234" is one and a part where the comma is the decimal
// mark, and 1234 for somebody who meant a thousands mark. The page says how it
// read such a count before anything is saved; the number itself and what is
// refused stay as they were.
func TestStockCount_SaysHowItReadAnAmbiguousMark(t *testing.T) {
	// The page's reader uses the shared own-digit rule (ut-docs#9013), so
	// window.utCurrency is loaded beside it.
	node, helper := nodeAndUtCurrency(t)
	raw, err := os.ReadFile("web/ui/pages/inventory.html")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "  function parseCount(")
	if start < 0 {
		t.Fatal("inventory.html has no parseCount")
	}
	end := strings.Index(src[start:], "\n  }\n")
	if end < 0 {
		t.Fatal("cannot find the end of parseCount")
	}
	fn := src[start : start+end+len("\n  }\n")]

	// One rule, not a private copy of it.
	if !strings.Contains(fn, "window.utCurrency.latinDigits(") || strings.Contains(fn, "0x06F0") {
		t.Errorf("parseCount does not use the shared digit rule:\n%s", fn)
	}

	const refused = -1
	type tc struct {
		Mark, Text string
		Value      float64
		Whole      string // the other reading; "" = only one reading, no note
	}
	cases := []tc{
		{",", "1,234", 1.234, "1234"},
		{",", "1.234", 1.234, "1234"},
		{",", "12,000", 12, "12000"},
		{",", "999,999", 999.999, "999999"},
		{",", " 1,234 ", 1.234, "1234"},
		// Only one reading. A page in Arabic or Persian has "." as its mark
		// here too (httpx.numberSeparators): both ways to type it are the
		// same number.
		{".", "1.234", 1.234, ""},
		{".", "١.٢٣٤", 1.234, ""},
		{".", "٤٥٫٠٠", 45, ""},
		{".", "45.00", 45, ""},
		{",", "1,5", 1.5, ""},
		{",", "1,23", 1.23, ""},
		{",", "0,234", 0.234, ""},
		{",", "1234,567", 1234.567, ""},
		{",", "1234", 1234, ""},
		{".", "1,5", 1.5, ""},
		{".", "۱٫۲۳۴", 1.234, ""},
		{".", "٤٥٫٥", 45.5, ""},
		{".", "٤٥", 45, ""},
		{",", "۴۵٫۵", 45.5, ""},
		// ٫ is only ever the decimal mark: no "or 1234?" note (ut-docs#9013).
		{",", "١٫٢٣٤", 1.234, ""},
		{",", "١,٢٣٤", 1.234, "1234"},
		// Refused, as before.
		{".", "1,234", refused, ""},
		{".", "١٬٢٣٤", refused, ""},
		{",", "1.234,5", refused, ""},
		{",", "1,2345", refused, ""},
	}
	in, _ := json.Marshal(cases)
	js := "var document = { body: { dataset: {} } }, window = {};\n" + helper + "\nvar decimalSep;\n" + fn + `
var out = ` + string(in) + `.map(function (c) {
  decimalSep = c.Mark;
  var p = parseCount(c.Text);
  return { Value: p.bad ? -1 : p.value, Whole: p.whole || '' };
});
process.stdout.write(JSON.stringify(out));`
	res, err := exec.Command(node, "-e", js).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var got []struct {
		Value float64
		Whole string
	}
	if err := json.Unmarshal(res, &got); err != nil || len(got) != len(cases) {
		t.Fatalf("bad answer %q: %v", res, err)
	}
	for i, c := range cases {
		if got[i].Value != c.Value || got[i].Whole != c.Whole {
			t.Errorf("decimal mark %q, typed %q: value %v, other reading %q; want %v, %q",
				c.Mark, c.Text, got[i].Value, got[i].Whole, c.Value, c.Whole)
		}
	}
}
