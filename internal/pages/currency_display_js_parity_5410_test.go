package pages

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
)

// ut-docs#5410: the client formatter (window.utCurrency.format in app.js)
// must write the same amount as Go for every registry currency in every
// display mode and in every language the till ships (ut-docs#8976). The sell screen, tender and cash-count fields use the JS
// twin; a code prefix ("AED 12.50") is where the two could drift.
func TestUtCurrencyFormat_MatchesGoForEveryCurrencyAndMode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if nodeRequired() {
			t.Fatal("node is not on PATH under CI: the browser-side money formatting check cannot run (add actions/setup-node to this job)")
		}
		t.Skip("node not installed")
	}
	chdirRoot(t)
	raw, err := os.ReadFile("web/public/app.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "window.utCurrency = (function(){")
	if start < 0 {
		t.Fatal("app.js has no window.utCurrency IIFE")
	}
	end := strings.Index(src[start:], "\n})();")
	if end < 0 {
		t.Fatal("cannot find the end of the utCurrency IIFE")
	}
	iife := src[start : start+end+len("\n})();")]

	type tc struct {
		Code, Mode, Locale string
		Display            string
		Suffix             bool
		Gap                string
		Decimals           int
		Minor              int64
		Thousands, Decimal string
		Digits, Grouping   string
		Want               string
		Dir                string
	}
	defer httpx.SnapshotStateForTests()()
	var cases []tc
	add := func(c httpx.CurrencyInfo, mode, locale string, minor int64) {
		// What base.html puts on <body> for this page's language.
		funcs := httpx.FuncsFor(locale)
		attr := func(name string) string { return funcs[name].(func() string)() }
		dir := "ltr"
		if httpx.IsRTL(locale) {
			dir = "rtl"
		}
		a := httpx.ActiveCurrency()
		cases = append(cases, tc{Code: c.Code, Mode: mode, Locale: locale, Dir: dir, Minor: minor,
			Display: a.Display, Suffix: funcs["currencyafter"].(func() bool)(), Gap: attr("currencygap"), Decimals: a.Decimals,
			Thousands: attr("thousandssep"), Decimal: attr("decimalsep"), Digits: attr("digitset"), Grouping: attr("numbergrouping"),
			Want: httpx.FormatMoneyDisplay(minor, locale)})
	}
	for _, c := range httpx.Currencies() {
		for _, mode := range []string{"auto", "symbol", "code", "own-before", "own-after"} {
			httpx.InitCurrency(c.Code)
			httpx.InitCurrencyOwnSymbol("")
			httpx.InitCurrencyDisplay(mode)
			if place, own := strings.CutPrefix(mode, "own-"); own {
				httpx.InitCurrencyDisplay("auto")
				httpx.InitCurrencyOwnSymbol(c.Code + ":" + place + ":€")
			}
			for _, locale := range []string{"en", "de-DE", "fr-FR", "es-ES", "it-IT", "pt-PT", "nl-NL", "el-GR", "tr-TR", "ar-SA", "fa-IR", "ur-PK", "en-IN", "zh-Hans", "ar-qa", "de-at", "pt-br", "es-mx", "de-ch", "fr-ch", "ar-ma", "sv"} {
				add(c, mode, locale, 1234567)
				add(c, mode, locale, -1250)
			}
		}
	}
	in, _ := json.Marshal(cases)
	script := `
const cases = ` + string(in) + `;
const out = [];
for (const c of cases) {
  const window = {};
  const document = { body: { dataset: { currencyDecimals: String(c.Decimals), currencyDisplay: c.Display, currencySuffix: c.Suffix ? '1' : '', currencyGap: c.Gap, numberThousands: c.Thousands, numberDecimal: c.Decimal, numberDigits: c.Digits, numberGrouping: c.Grouping } }, documentElement: { dir: c.Dir } };
  new Function('window', 'document', ` + "`" + `"use strict";` + "`" + ` + ` + "`" + `\n` + "`" + ` + ` + string(mustJSON(iife)) + `)(window, document);
  out.push(window.utCurrency.format(c.Minor));
}
console.log(JSON.stringify(out));
`
	f := filepath.Join(t.TempDir(), "parity.js")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := exec.Command(node, f).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, b)
	}
	var got []string
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("node output %q: %v", b, err)
	}
	if len(got) != len(cases) {
		t.Fatalf("got %d results for %d cases", len(got), len(cases))
	}
	for i, c := range cases {
		if got[i] != c.Want {
			t.Errorf("%s/%s/%s: JS %q, Go %q", c.Code, c.Mode, c.Locale, got[i], c.Want)
		}
	}
}

func mustJSON(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}
