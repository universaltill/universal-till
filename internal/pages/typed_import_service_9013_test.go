package pages

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#9013: a corrected import price typed in own digits goes through the
// strict money grammar. catimport.ParsePrice, which drops what it does not
// know, read "45٫50" as 4550.00 and "1٫234" on a yen shop as 1234.
func TestImport_CorrectedPriceOwnDigits(t *testing.T) {
	const refused = -1
	for i, c := range []struct {
		currency, text string
		want           int64
	}{
		{"GBP", "45٫50", 4550},
		{"GBP", "٤٥٫٥٠", 4550},
		{"GBP", "۴۵.۵۰", 4550},
		{"GBP", "٤5", 4500},
		{"GBP", "١٬٢٣٤", refused},
		{"GBP", "1٫234", refused},
		{"GBP", "٤٥،٥٠", refused},
		{"JPY", "1٫234", refused},
		{"JPY", "٤٥", 45},
		// The shop's currency symbol and well-formed grouping are still read.
		{"GBP", "£4.50", 450},
		{"GBP", "1,234.50", 123450},
		{"GBP", "45,50", 4550},
		{"JPY", "1,234", refused},
		{"JPY", "1,234,567", 1234567},
		// Latin characters the file parser drops or misplaces.
		{"GBP", "45x50", refused},
		{"GBP", "4 5.50", refused},
		{"GBP", "45..50", refused},
		{"GBP", "1,23.45", refused},
		{"GBP", "-45", refused},
		{"GBP", "45%", refused},
	} {
		t.Run(fmt.Sprintf("%s_%d", c.currency, i), func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			resetStagedCatalog(t)
			dp := newImportTestDeps(t)
			initAuthTestI18n(t)
			httpx.InitCurrency(c.currency)
			t.Cleanup(func() { httpx.InitCurrency("GBP") })
			mux := http.NewServeMux()
			registerImport(mux, dp)
			id, _ := previewAndExtractStagedID(t, mux, "Name,SKU,Price\nTyped,OD1,nope\n")
			body, ct := multipartFields(t, map[string]string{
				"commit": "1", "staged_id": id, "row_include_0": "1", "row_price_0": c.text,
			})
			rec := postImport(t, mux, body, ct)
			if rec.Code != http.StatusOK {
				t.Fatalf("commit: %d %s", rec.Code, rec.Body.String())
			}
			price := int64(refused)
			_ = dp.Db.QueryRow(`SELECT base_price FROM items WHERE sku = 'OD1'`).Scan(&price)
			if price != c.want {
				t.Errorf("%s corrected price %q stored %d, want %d", c.currency, c.text, price, c.want)
			}
			if c.want == refused && !strings.Contains(rec.Body.String(), "could not be read as an amount") {
				t.Errorf("%q: the refusal is not shown", c.text)
			}
		})
	}
}

// Tester, ut-docs#9013: the same field, typed on an Arabic keyboard that writes
// 0-9 (its comma key is U+060C), or pasted with a full-width digit or a real
// minus sign. None holds an Arabic digit, so each still goes to
// catimport.ParsePrice, which drops the character it does not know: the item
// is saved at another price than the one typed. Each must be refused.
func TestImport_CorrectedPriceNeverDropsATypedCharacter(t *testing.T) {
	for i, c := range []struct{ currency, text string }{
		{"GBP", "45\u060C50"}, // read as 4550.00
		{"JPY", "1\u060C234"}, // read as 1234
		{"GBP", "4\uFF15.50"}, // full-width 5 dropped: 4.50
		{"GBP", "\u221245"},   // minus sign dropped: 45.00
	} {
		t.Run(fmt.Sprintf("%s_%d", c.currency, i), func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			resetStagedCatalog(t)
			dp := newImportTestDeps(t)
			initAuthTestI18n(t)
			httpx.InitCurrency(c.currency)
			t.Cleanup(func() { httpx.InitCurrency("GBP") })
			mux := http.NewServeMux()
			registerImport(mux, dp)
			id, _ := previewAndExtractStagedID(t, mux, "Name,SKU,Price\nTyped,OD1,nope\n")
			body, ct := multipartFields(t, map[string]string{
				"commit": "1", "staged_id": id, "row_include_0": "1", "row_price_0": c.text,
			})
			rec := postImport(t, mux, body, ct)
			price := int64(-1)
			_ = dp.Db.QueryRow(`SELECT base_price FROM items WHERE sku = 'OD1'`).Scan(&price)
			if price != -1 {
				t.Errorf("%s corrected price %q stored %d, want it refused", c.currency, c.text, price)
			}
			if !strings.Contains(rec.Body.String(), "could not be read as an amount") {
				t.Errorf("%q: the refusal is not shown", c.text)
			}
		})
	}
}

// The service charge rate is typed in the raw settings table and stored as
// text: what is stored (and synced) is 0-9.
func TestSettingsUpsert_ServiceChargeOwnDigitsStoredLatin(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	for in, want := range map[string]string{"١٢٫٥": "12.5", "۱۰": "10"} {
		rec := postForm(mux, "/api/settings/upsert", url.Values{"key": {common.KeyServiceChargeRate}, "value": {in}}, &mgrUser)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upsert %q = %d %s", in, rec.Code, rec.Body.String())
		}
		got, _, err := d.Settings.Get(t.Context(), common.KeyServiceChargeRate)
		if err != nil || got != want {
			t.Errorf("stored %q for %q (%v), want %q", got, in, err, want)
		}
	}
	rec := postForm(mux, "/api/settings/upsert", url.Values{"key": {common.KeyServiceChargeRate}, "value": {"١٬٥"}}, &mgrUser)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("upsert ١٬٥ = %d, want 400", rec.Code)
	}
}

// Tester re-verify, ut-docs#9013: what the corrected-price field still reads
// beyond the plain grammar (one shop symbol, the locale's own grouping), and
// the near misses it must refuse. Each accepted row is the amount an operator
// writing that way means; none may be read as another amount. One group with
// no fraction ("1,234") is refused on every currency.
func TestImport_CorrectedPriceSymbolAndGrouping(t *testing.T) {
	const refused = -1
	t.Cleanup(func() { httpx.InitCurrency("GBP") })
	for _, c := range []struct {
		currency, locale, text string
		want                   int64
	}{
		{"GBP", "en", "4.50£", 450},
		{"GBP", "en", "£ 4.50", 450},
		{"GBP", "en", "££4.50", refused},
		{"GBP", "en", "£4.50£", refused},
		{"GBP", "en", "4£50", refused},
		{"GBP", "en", "$4.50", refused},
		{"GBP", "en", "GBP 4.50", refused},
		{"GBP", "en", "£1,234.50", 123450},
		{"GBP", "en", "£٤٥٫٥٠", 4550},
		{"GBP", "en", "1,234", refused},
		{"GBP", "en", "£1,234", refused},
		{"GBP", "en", "1,234,567", 123456700},
		{"GBP", "en", "1.234", refused},
		{"GBP", "en", "1.234,50", refused},
		{"GBP", "en", "1,234,56", refused},
		{"GBP", "en", "01,234", refused},
		{"GBP", "en", "1,234.", refused},
		{"GBP", "en", "1 234.50", refused},
		{"GBP", "ar", "١,٢٣٤.٥٠", refused},
		{"GBP", "ar", "١٬٢٣٤٫٥٠", refused},
		{"GBP", "ar", "1,234٫50", refused},
		{"EUR", "de", "1.234,50", 123450},
		{"EUR", "de", "1.234", refused},
		{"EUR", "de", "1.234.567", 123456700},
		{"EUR", "de", "1,234", refused},
		{"EUR", "de", "1,234.50", refused},
		{"EUR", "de", "4,50 €", 450},
		{"EUR", "fr", "1 234,50", 123450},
		{"EUR", "fr", "1 234", refused},
		{"CHF", "de-ch", "1'234.50", 123450},
		{"CHF", "de-ch", "1'234", refused},
		{"JPY", "en", "1.234", refused},
		{"JPY", "de", "1.234", refused},
		{"JPY", "en", "45.00", refused},
		// Three decimals: a lone group is never read as thousands.
		{"KWD", "en", "1.250", 1250},
		{"KWD", "ar", "1.250", 1250},
		{"KWD", "en", "1,250", refused},
		{"KWD", "de", "1.250", refused},
		{"KWD", "de", "1,250", 1250},
		{"KWD", "en", "1,250.000", 1250000},
		{"KWD", "en", "1٫250", 1250},
		{"KWD", "en", "١٫٢٥٠", 1250},
		{"KWD", "en", "12,345", refused},
		{"KWD", "en", "KWD 1,250", refused},
		{"IRR", "fa", "1,250,000", 1250000},
		{"IRR", "fa", "۱٬۲۵۰٬۰۰۰", refused},
	} {
		httpx.InitCurrency(c.currency)
		got, err := parseCorrectedPrice(c.text, httpx.ActiveCurrency().Decimals, c.locale)
		if err != nil {
			got = refused
		}
		if got != c.want {
			t.Errorf("%s/%s %q read as %d, want %d", c.currency, c.locale, c.text, got, c.want)
		}
	}
}
