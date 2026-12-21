package web_test

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/web"
)

// Owner 2026-12-16: the on-screen keyboard gets a language switch, and its
// layouts are data (web/public/osk-layouts.js). These tests keep that data
// complete: every layout has every layer, no key twice in a layer, the right
// text direction, and every language the till ships has a layout to default to.

type oskLayout struct {
	Name      string              `json:"name"`
	Short     string              `json:"short"`
	Locale    string              `json:"locale"`
	Dir       string              `json:"dir"`
	Letters   [][]string          `json:"letters"`
	Shift     json.RawMessage     `json:"shift"`
	Punct     []string            `json:"punct"`
	Longpress map[string][]string `json:"longpress"`
	Labels    map[string]string   `json:"labels"`
}

type oskData struct {
	Order   []string             `json:"order"`
	Aliases map[string]string    `json:"aliases"`
	Symbols [][]string           `json:"symbols"`
	Layouts map[string]oskLayout `json:"layouts"`
}

const (
	oskShift = "⇧"
	oskBack  = "⌫"
	// The widest row that still fits 1024px with keys at least 44px wide
	// (#osk padding .5rem each side, .3rem gaps at the 17px root size).
	oskMaxRowKeys = 13
)

func loadOSKLayouts(t *testing.T) oskData {
	t.Helper()
	b, err := fs.ReadFile(web.FS, "public/osk-layouts.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	const marker = "window.UT_OSK_LAYOUTS = "
	i := strings.Index(src, marker)
	if i < 0 {
		t.Fatalf("osk-layouts.js: no %q assignment", marker)
	}
	body := strings.TrimSpace(src[i+len(marker):])
	body = strings.TrimSuffix(body, ";")
	var d oskData
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("osk-layouts.js is not strict JSON after the assignment: %v", err)
	}
	return d
}

// shiftRows returns the explicit shift layer, or nil for "upper".
func shiftRows(t *testing.T, id string, raw json.RawMessage) [][]string {
	t.Helper()
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s != "upper" {
			t.Errorf("%s: shift %q: want \"upper\" or rows", id, s)
		}
		return nil
	}
	var rows [][]string
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Errorf("%s: shift is neither \"upper\" nor rows: %v", id, err)
	}
	if rows == nil {
		t.Errorf("%s: shift layer missing", id)
	}
	return rows
}

func checkLayer(t *testing.T, where string, rows [][]string) {
	t.Helper()
	if len(rows) != 4 {
		t.Errorf("%s: %d rows, want 4 (digits + 3 letter rows; osk.js adds the bottom row)", where, len(rows))
		return
	}
	seen := map[string]bool{}
	for ri, row := range rows {
		if len(row) == 0 || len(row) > oskMaxRowKeys {
			t.Errorf("%s row %d: %d keys, want 1..%d (no overflow at 1024px)", where, ri, len(row), oskMaxRowKeys)
		}
		for _, k := range row {
			if k == "" {
				t.Errorf("%s row %d: empty key", where, ri)
			}
			if seen[k] {
				t.Errorf("%s: key %q twice in one layer", where, k)
			}
			seen[k] = true
		}
	}
	if n := len(rows[0]); n != 10 {
		t.Errorf("%s: first row has %d keys, want the 10 digits", where, n)
	}
	last := rows[3]
	if last[len(last)-1] != oskBack {
		t.Errorf("%s: last row must end with %s", where, oskBack)
	}
}

func TestOSKLayouts_EveryLayoutIsComplete(t *testing.T) {
	d := loadOSKLayouts(t)
	if len(d.Layouts) == 0 {
		t.Fatal("no layouts")
	}
	checkLayer(t, "symbols", d.Symbols)

	inOrder := map[string]int{}
	for _, id := range d.Order {
		inOrder[id]++
		if _, ok := d.Layouts[id]; !ok {
			t.Errorf("order names %q, which has no layout", id)
		}
	}
	for id, l := range d.Layouts {
		if inOrder[id] != 1 {
			t.Errorf("%s: listed %d times in order, want once (or the globe menu cannot offer it)", id, inOrder[id])
		}
		if l.Name == "" || l.Short == "" || l.Locale == "" {
			t.Errorf("%s: name, short and locale are required", id)
		}
		checkLayer(t, id+" letters", l.Letters)
		if len(l.Letters) == 4 && l.Letters[3][0] != oskShift {
			t.Errorf("%s letters: last row must start with %s", id, oskShift)
		}
		if rows := shiftRows(t, id, l.Shift); rows != nil {
			checkLayer(t, id+" shift", rows)
			if rows[3][0] != oskShift {
				t.Errorf("%s shift: last row must start with %s (the way back)", id, oskShift)
			}
		}
		if len(l.Punct) != 2 || l.Punct[0] == "" || l.Punct[1] == "" {
			t.Errorf("%s: punct must be the two keys beside Space", id)
		}
		letters := map[string]bool{}
		for _, row := range l.Letters {
			for _, k := range row {
				letters[k] = true
			}
		}
		for k, alts := range l.Longpress {
			if !letters[k] {
				t.Errorf("%s longpress: %q is not a key of the letters layer", id, k)
			}
			if len(alts) == 0 {
				t.Errorf("%s longpress %q: no alternates", id, k)
			}
			seen := map[string]bool{}
			for _, a := range alts {
				if a == "" || a == k || seen[a] {
					t.Errorf("%s longpress %q: empty, self or repeated alternate %q", id, k, a)
				}
				seen[a] = true
			}
		}
		for k, label := range l.Labels {
			if label == "" {
				t.Errorf("%s labels %q: empty label", id, k)
			}
		}
	}
}

// RTL flag: a layout is rtl exactly when its language is (the same list the
// page direction uses), so typing Arabic or Persian sets the field to
// dir="auto" and no Latin layout ever does.
func TestOSKLayouts_RTLFlagMatchesLanguage(t *testing.T) {
	d := loadOSKLayouts(t)
	for id, l := range d.Layouts {
		want := "ltr"
		if httpx.IsRTL(l.Locale) {
			want = "rtl"
		}
		if l.Dir != want {
			t.Errorf("%s (%s): dir %q, want %q", id, l.Locale, l.Dir, want)
		}
	}
	for _, id := range []string{"ar", "fa"} {
		if d.Layouts[id].Dir != "rtl" {
			t.Errorf("%s must be rtl", id)
		}
	}
}

// Every UI language the till ships defaults to a layout of its own (or a
// named alias). Chinese is the one exception: pinyin needs an input method
// (separate card), so a zh till keeps the device keyboard and the globe.
func TestOSKLayouts_EveryShippedLanguageHasALayout(t *testing.T) {
	d := loadOSKLayouts(t)
	imePending := map[string]bool{"zh": true}
	shipped := []string{"en", "de", "tr", "fr", "es", "pt", "ar", "fa", "zh_Hans", "ms", "el", "it", "ru"}
	for _, loc := range shipped {
		lang := strings.ToLower(loc)
		if i := strings.IndexAny(lang, "-_"); i > 0 {
			lang = lang[:i]
		}
		if imePending[lang] {
			if _, ok := d.Layouts[lang]; ok {
				t.Errorf("%s now has a layout: drop it from imePending", lang)
			}
			continue
		}
		if _, ok := d.Layouts[lang]; ok {
			continue
		}
		if a, ok := d.Aliases[lang]; ok {
			if _, ok := d.Layouts[a]; !ok {
				t.Errorf("alias %s -> %s: no such layout", lang, a)
			}
			continue
		}
		t.Errorf("UI language %s has no keyboard layout and no alias", loc)
	}
}
