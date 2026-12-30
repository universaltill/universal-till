package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8894: a Qatar shop (no VAT) set up by the wizard gets QAR, 0 %,
// tax-inclusive prices, the ar-QA locale and no starter tax code above 0 %.

func setUpQatarShop(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	prevLocale := httpx.DefaultLocale()
	t.Cleanup(func() { httpx.SetDefaultLocale(prevLocale) })
	mux, d := newRealDBDeps(t)
	rec := postForm(mux, "/api/setup", setupForm(url.Values{
		"country": {"QA"}, "currency": {"QAR"}, "tax_rate_pct": {"0"}, "tax_inclusive": {"on"},
		"city": {"Doha"}, "shop_type": {"retail"},
	}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup POST: %d %.300s", rec.Code, rec.Body.String())
	}
	return mux, d
}

func TestSetupPage_QatarTilePrefill(t *testing.T) {
	withOSLocale(t, "", "Asia/Qatar") // no locale: no ?lang= redirect
	mux, _ := newRealDBDeps(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup: %d", rec.Code)
	}
	want := `value="QA" data-currency="QAR" data-tax="0" data-taxinc="on"`
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("the Qatar tile must prefill %q", want)
	}
}

func TestSetupPOST_QatarShop(t *testing.T) {
	mux, d := setUpQatarShop(t)
	st := d.CurrentState()
	if st.Country != "QA" || st.Currency != "QAR" || st.TaxRateBP != 0 || !st.TaxInclusive || st.Locale != "ar-QA" {
		t.Fatalf("state = country %q currency %q rate %d inclusive %v locale %q, want QA QAR 0 true ar-QA",
			st.Country, st.Currency, st.TaxRateBP, st.TaxInclusive, st.Locale)
	}
	for key, want := range map[string]string{common.KeyCountry: "QA", common.KeyCurrency: "QAR"} {
		if v, _, _ := d.Settings.Get(t.Context(), key); v != want {
			t.Errorf("stored %s = %q, want %q", key, v, want)
		}
	}
	var above int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM tax_codes WHERE is_active = 1 AND (rate_basis_points > 0 OR COALESCE(takeaway_rate_basis_points, 0) > 0)`).Scan(&above); err != nil || above != 0 {
		t.Errorf("active tax codes above 0 %% = %d (err %v), want none", above, err)
	}
	if _, _, active := starterRate(t, d, "tax_red"); active {
		t.Error("tax_red must be inactive: Qatar has no reduced rate")
	}
	t.Setenv("UT_AUTH", "off")
	registerTaxCodes(mux, d)
	if strings.Contains(getTaxCodesPage(t, mux), `data-testid="starter-tax-mismatch"`) {
		t.Error("a fresh Qatar till must show no starter-rate warning")
	}
}

// The service charge is optional and off by default, and (unlike Turkey) a
// manager may set it.
func TestQatarShop_ServiceChargeOffByDefaultAndSettable(t *testing.T) {
	mux, d := setUpQatarShop(t)
	t.Setenv("UT_AUTH", "off")
	if got := d.CurrentState().ServiceChargeRateBasisPoints; got != 0 {
		t.Fatalf("fresh Qatar till service charge = %d, want 0", got)
	}
	if _, err := d.Db.Exec(`INSERT INTO items(id,sku,name,base_price,tax_code_id,is_active) VALUES('itm-qa','QA1','Dates',1000,'tax_std',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`INSERT INTO inventory(id,item_id,variant_id,location_id,quantity,updated_at) VALUES('inv-qa','itm-qa',NULL,'loc_main',50,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	pm, err := plugins.Init(t.Context(), d.Cfg, d.Db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	d.Pm = pm
	d.Engine = pos.NewServiceWithResolver(pos.Config{TaxInclusive: true}, stubResolver{
		"QA1": {SKU: "QA1", Name: "Dates", Qty: 1, PriceCents: 1000, ItemID: "itm-qa"},
	})
	applyEngineConfig(t.Context(), d)
	registerPOSAPI(mux, d)

	sell := func() (total, tax int64, labels map[string]string) {
		t.Helper()
		for range 2 {
			if _, err := d.Engine.Scan("QA1"); err != nil {
				t.Fatalf("scan: %v", err)
			}
		}
		if rec := posPostForm(mux, "/api/pos/tender", "method=cash&amount=0"); rec.Code != http.StatusOK {
			t.Fatalf("tender: %d %.300s", rec.Code, rec.Body.String())
		}
		var receiptNo string
		if err := d.Db.QueryRow(`SELECT receipt_no, total, tax_total FROM sales ORDER BY rowid DESC LIMIT 1`).Scan(&receiptNo, &total, &tax); err != nil {
			t.Fatal(err)
		}
		doc, err := buildReceiptDoc(t.Context(), d, receiptNo)
		if err != nil {
			t.Fatal(err)
		}
		return total, tax, totalsByLabel(doc)
	}
	label := func(key string) string { return httpx.T(httpx.DefaultLocale(), key) }

	total, tax, rows := sell()
	if total != 2000 || tax != 0 {
		t.Fatalf("sale total/tax = %d/%d, want 2000/0", total, tax)
	}
	for _, key := range []string{"basket.subtotal", "basket.tax", "journal.detail.service_charge"} {
		if _, ok := rows[label(key)]; ok {
			t.Errorf("receipt must have no %s row: %+v", key, rows)
		}
	}
	if _, ok := rows[label("receipt.paper.total")]; !ok {
		t.Errorf("receipt must have a total row: %+v", rows)
	}

	rec := postForm(mux, "/api/settings/upsert", url.Values{"key": {common.KeyServiceChargeRate}, "value": {"10"}}, &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("saving a 10 %% service charge = %d, want 204: %s", rec.Code, rec.Body.String())
	}
	applyEngineConfig(t.Context(), d)
	total, _, rows = sell()
	if total != 2200 {
		t.Errorf("total with 10 %% service charge = %d, want 2200", total)
	}
	if _, ok := rows[label("journal.detail.service_charge")]; !ok {
		t.Errorf("receipt must have the service charge row: %+v", rows)
	}
}
