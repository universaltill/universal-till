package pages

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/print"
)

// ut-docs#8976: a German shop's receipt prints "12,00 €", with a
// plain space, inside the receipt width, as the printer's own bytes.
func TestMoneySign_PrintedReceiptInGerman(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	defer httpx.SnapshotStateForTests()()
	ctx := t.Context()
	setSeller(t, dp)
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
	for key, v := range map[string]string{"store.currency": "EUR", "store.locale": "de-DE"} {
		if err := dp.Settings.Set(ctx, key, v); err != nil {
			t.Fatal(err)
		}
	}
	httpx.InitCurrency("EUR")
	pinDefaultLocale(t, "de-DE")
	doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Charset != "cp858" {
		t.Fatalf("charset = %q, want cp858", doc.Charset)
	}
	text := print.RenderText(doc)
	if !strings.Contains(text, " €") || strings.Contains(text, "€0") || strings.Contains(text, "€1") || strings.Contains(text, "\u00a0") {
		t.Errorf("printed receipt:\n%s", text)
	}
	for _, row := range strings.Split(text, "\n") {
		if n := utf8.RuneCountInString(row); n > print.Width {
			t.Errorf("row of %d columns, the paper has %d: %q", n, print.Width, row)
		}
	}
	raw := print.Render(doc)
	if !bytes.Contains(raw, []byte{'0', ' ', 0xD5}) {
		t.Error("the receipt bytes hold no amount ending in a space and CP858's euro sign")
	}
	if bytes.Contains(raw, []byte{' ', '?'}) {
		t.Error("a sign or space was printed as '?'")
	}
}

// Every page tells the browser code where its language writes the sign, and
// the own-symbol form starts with that place.
func TestMoneySign_PageAttributesFollowTheLanguage(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	httpx.InitCurrency("EUR")
	for _, c := range []struct{ lang, want string }{
		{"de", `data-currency-suffix="1" data-currency-gap="` + "\u00a0" + `"`},
		{"en", `data-currency-suffix=""`},
	} {
		body := getAs(mux, "/settings?lang="+c.lang, &mgrUser).Body.String()
		if !strings.Contains(body, c.want) {
			i := strings.Index(body, "data-currency-suffix")
			t.Errorf("%s: want %s, got %s", c.lang, c.want, body[max(i, 0):min(max(i, 0)+80, len(body))])
		}
		if c.lang == "en" && strings.Contains(body, "data-currency-gap") {
			t.Error("en: £/€ touch the digits, no gap attribute expected")
		}
	}
	for locale, want := range map[string]string{"de-DE": "after", "en-GB": "before"} {
		pinDefaultLocale(t, locale)
		body := getAs(mux, "/settings", &mgrUser).Body.String()
		if !strings.Contains(body, `<option value="`+want+`" selected`) {
			t.Errorf("%s: the own-symbol position does not start at %q", locale, want)
		}
	}
}

// The formatter is for people. Stored data, exports, the signing service and
// payment providers get minor units or plain decimals, never its text: no
// package that builds them may call it, and no CSV row may carry it.
func TestMoneySign_NoExportOrPayloadUsesTheFormatter(t *testing.T) {
	chdirRoot(t)
	seen := 0
	err := filepath.WalkDir("internal", func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		seen++
		screen := false
		for _, dir := range []string{"internal/httpx/", "internal/pages/", "internal/pluginview/", "internal/ui/", "internal/recovery/"} {
			screen = screen || strings.HasPrefix(filepath.ToSlash(path), dir)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if !strings.Contains(line, "FormatMoney") || strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if !screen || strings.Contains(line, "cw.Write") || strings.Contains(line, "csvSafe") {
				t.Errorf("%s:%d builds data with the display formatter: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil || seen < 200 {
		t.Fatalf("walked %d files, err %v", seen, err)
	}
}

// The printed invoice has every amount as "12,00 €" with a plain space: lines,
// unit prices, VAT rows and totals.
func TestMoneySign_PrintedInvoiceInGerman(t *testing.T) {
	_, dp := newInvoiceTestDeps(t)
	defer httpx.SnapshotStateForTests()()
	setSeller(t, dp)
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
	sale, _, err := data.NewPOSRepo(dp.Db).GetSaleDetail(t.Context(), "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := issueInvoice(t.Context(), dp, sale, "invoice", "", "Jane Doe", "", "", "user1")
	if err != nil {
		t.Fatal(err)
	}
	httpx.InitCurrency("EUR")
	pinDefaultLocale(t, "de-DE")
	doc := buildInvoiceDoc(t.Context(), dp, inv, sale)
	texts := []string{}
	for _, l := range doc.Lines {
		texts = append(texts, l.Amount, l.Sub)
	}
	for _, kv := range doc.Totals {
		texts = append(texts, kv.Amount)
	}
	if len(texts) < 7 {
		t.Fatalf("too few amounts: %q", texts)
	}
	for _, s := range texts {
		if !strings.Contains(s, " €") || strings.Contains(s, "\u00a0€") {
			t.Errorf("printed amount %q, want a plain space before the sign", s)
		}
	}
}

// The examples in the currency settings keep their order inside the
// right-to-left list.
func TestMoneySign_SettingsExampleIsIsolated(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	httpx.InitCurrency("AED")
	for locale, open := range map[string]string{"ar": "\u2067", "fa": "\u2066"} {
		for _, o := range currencyDisplayOptions("auto", locale) {
			if !strings.Contains(o.Label, open) || !strings.Contains(o.Label, "\u2069") {
				t.Errorf("%s %s: %q has no isolate", locale, o.Value, o.Label)
			}
		}
	}
}
