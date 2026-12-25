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
// Needs node on PATH; without it the test is skipped (the Go parser has the
// same checks in internal/httpx).
func TestUtCurrency_BrowserParseFollowsTheLocaleAndRoundTrips(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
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
	helper := js[start : start+end+len("\n})();")]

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
