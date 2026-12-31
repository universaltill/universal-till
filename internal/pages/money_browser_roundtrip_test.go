package pages

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The browser's own amount helper (window.utCurrency in web/public/app.js)
// run under node with the page attributes a till of each decimal separator
// and each number of decimals has. Money review H2: on a comma-decimal till
// in a three-decimal currency, toMajor(3563) gave "3,563" and parseMinor of
// that was NaN, so the item price editor read its own prefill as 0.
//
// Needs node on PATH. On a developer machine without node the test is
// skipped; under CI (the CI environment variable is set) a missing node is
// a failure, so this check cannot drop out of CI unnoticed.
func TestUtCurrency_BrowserParseFollowsTheLocaleAndRoundTrips(t *testing.T) {
	node, helper := nodeAndUtCurrency(t)
	script := `
const out = [];
for (const sep of [',', '.']) {
  for (const decimals of [0, 2, 3]) {
    const document = { body: { dataset: { currencyDecimals: String(decimals), currencyDisplay: 'KWD', numberDecimal: sep, numberThousands: sep === ',' ? '.' : ',' } } };
    const window = {};
    ` + helper + `
    const u = window.utCurrency;
    for (const x of [0, 5, 50, 250, 1000, 1250, 3563, 12345, 999999, 1234567]) {
      const prefill = u.toMajor(x);
      out.push({ kind: 'roundtrip', sep, decimals, x, prefill, back: u.parseMinor(prefill), toMinor: u.toMinor(prefill) });
    }
    for (const text of ['1,250', '1.250', '1,25', '1.25', '1,5', '2', '1,2345', '1.2345', '0,005', '0.005']) {
      const n = u.parseMinor(text);
      out.push({ kind: 'parse', sep, decimals, text, back: Number.isNaN(n) ? null : n });
    }
  }
}
console.log(JSON.stringify(out));
`
	file := filepath.Join(t.TempDir(), "utcurrency.js")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(node, file).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var rows []struct {
		Kind     string `json:"kind"`
		Sep      string `json:"sep"`
		Decimals int    `json:"decimals"`
		X        int64  `json:"x"`
		Prefill  string `json:"prefill"`
		Text     string `json:"text"`
		Back     *int64 `json:"back"`
		ToMinor  int64  `json:"toMinor"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("node output: %v\n%s", err, raw)
	}
	// What a three-decimal till reads, by its decimal separator.
	want3 := map[string]map[string]int64{
		",": {"1,250": 1250, "1,25": 1250, "1.25": 1250, "1,5": 1500, "2": 2000, "0,005": 5},
		".": {"1.250": 1250, "1,25": 1250, "1.25": 1250, "1,5": 1500, "2": 2000, "0.005": 5},
	}
	seen := 0
	for _, r := range rows {
		switch r.Kind {
		case "roundtrip":
			seen++
			if r.Back == nil || *r.Back != r.X || r.ToMinor != r.X {
				t.Errorf("separator %q, %d decimals: parseMinor(toMajor(%d)) = parseMinor(%q) = %v (toMinor %d)", r.Sep, r.Decimals, r.X, r.Prefill, ptrText(r.Back), r.ToMinor)
			}
		case "parse":
			if r.Decimals != 3 {
				continue
			}
			seen++
			want, ok := want3[r.Sep][r.Text]
			switch {
			case ok && (r.Back == nil || *r.Back != want):
				t.Errorf("separator %q, 3 decimals: parseMinor(%q) = %v, want %d", r.Sep, r.Text, ptrText(r.Back), want)
			case !ok && r.Back != nil:
				t.Errorf("separator %q, 3 decimals: parseMinor(%q) = %d, want it refused", r.Sep, r.Text, *r.Back)
			}
		}
	}
	if seen < 60 {
		t.Fatalf("only %d cases came back from node", seen)
	}
}

func ptrText(p *int64) string {
	if p == nil {
		return "NaN"
	}
	b, _ := json.Marshal(*p)
	return string(b)
}

// nodeAndUtCurrency finds node and cuts window.utCurrency out of app.js.
func nodeAndUtCurrency(t *testing.T) (node, helper string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		if nodeRequired() {
			t.Fatal("node is not on PATH under CI: the browser-side amount checks cannot run (add actions/setup-node to this job)")
		}
		t.Skip("node is not on PATH: the browser-side amount helper is not exercised here")
	}
	chdirRoot(t)
	src, err := os.ReadFile("web/public/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(src)
	start := strings.Index(js, "window.utCurrency = (function(){")
	if start < 0 {
		t.Fatal("window.utCurrency not found in app.js")
	}
	end := strings.Index(js[start:], "\n})();")
	if end < 0 {
		t.Fatal("end of window.utCurrency not found in app.js")
	}
	return node, js[start : start+end+len("\n})();")]
}

// nodeRequired: under CI a missing node fails the browser-side tests.
func nodeRequired() bool { return os.Getenv("CI") != "" }

func TestNodeRequired_UnderCI(t *testing.T) {
	t.Setenv("CI", "true")
	if !nodeRequired() {
		t.Fatal("with CI set a missing node must fail the browser-side tests, not skip them")
	}
	t.Setenv("CI", "")
	if nodeRequired() {
		t.Fatal("without CI a missing node only skips")
	}
}

// The browser's reader and the server's agree on the edges in
// internal/httpx/testdata/money_edges.json (the server side is
// TestParseMoneyMajorIn_EdgesSharedWithTheBrowser): the largest amount, an
// amount beyond the safe range, and a minus in a field that allows none. A
// signed field (the shift adjustment) asks for the sign explicitly.
func TestUtCurrency_BrowserAndServerAgreeOnTheEdges(t *testing.T) {
	node, helper := nodeAndUtCurrency(t)
	edges, err := os.ReadFile("internal/httpx/testdata/money_edges.json")
	if err != nil {
		t.Fatal(err)
	}
	script := `
const cases = ` + string(edges) + `;
const out = [];
function helperFor(decimals, sep) {
  const document = { body: { dataset: { currencyDecimals: String(decimals), currencyDisplay: 'KWD', numberDecimal: sep, numberThousands: sep === ',' ? '.' : ',' } } };
  const window = {};
  ` + helper + `
  return window.utCurrency;
}
for (const c of cases) {
  const u = helperFor(c.decimals, c.decimal_sep);
  const n = u.parseMinor(c.text);
  out.push({ text: c.text, decimals: c.decimals, sep: c.decimal_sep, ok: c.ok, want: String(c.want), got: Number.isNaN(n) ? null : String(n), toMinor: String(u.toMinor(c.text)) });
}
const s = helperFor(3, ',');
const signed = { a: s.parseMinor('-1,250', true), b: s.toMinor('-1,250', true), c: s.parseMinor('1,250', true), d: s.toMinor('-1,250'), e: helperFor(2, '.').parseMinor('-1.25', true) };
console.log(JSON.stringify({ out, signed }));
`
	file := filepath.Join(t.TempDir(), "edges.js")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command(node, file).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var res struct {
		Out []struct {
			Text     string  `json:"text"`
			Decimals int     `json:"decimals"`
			Sep      string  `json:"sep"`
			OK       bool    `json:"ok"`
			Want     string  `json:"want"`
			Got      *string `json:"got"`
			ToMinor  string  `json:"toMinor"`
		} `json:"out"`
		Signed map[string]*int64 `json:"signed"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("node output: %v\n%s", err, raw)
	}
	if len(res.Out) < 134 {
		t.Fatalf("only %d edge cases came back", len(res.Out))
	}
	for _, r := range res.Out {
		switch {
		case r.OK && (r.Got == nil || *r.Got != r.Want):
			got := "NaN"
			if r.Got != nil {
				got = *r.Got
			}
			t.Errorf("separator %q, %d decimals: parseMinor(%q) = %s, the server reads %s", r.Sep, r.Decimals, r.Text, got, r.Want)
		case !r.OK && r.Got != nil:
			t.Errorf("separator %q, %d decimals: parseMinor(%q) = %s, the server refuses it", r.Sep, r.Decimals, r.Text, *r.Got)
		case !r.OK && r.ToMinor != "0":
			t.Errorf("separator %q, %d decimals: toMinor(%q) = %s, want 0 for a refused amount", r.Sep, r.Decimals, r.Text, r.ToMinor)
		}
	}
	want := map[string]int64{"a": -1250, "b": -1250, "c": 1250, "d": 0, "e": -125}
	for k, w := range want {
		if g := res.Signed[k]; g == nil || *g != w {
			t.Errorf("signed case %s = %s, want %d", k, ptrText(g), w)
		}
	}
}
