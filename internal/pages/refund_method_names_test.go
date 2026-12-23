package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
)

// Plugin test 2026-12-20 (German test shop, payment-zvt): the refund
// screen's method list and the journal detail of the refund showed raw
// method ids ("cash", "zvt") where the tender screen shows the method's
// name (its payment_methods label through T: "Bar"/"Cash", "Card (ZVT
// terminal)"). Every place in the refund flow now names a method the way the
// tender screen does, also once the plugin that owns it is turned off.
func TestRefundFlow_MethodsShowTheirNamesNotRawIDs(t *testing.T) {
	rig := newRefCardRig(t, func(int) string { return `"pi_names"` }, "")
	registerJournal(rig.mux, rig.dp)
	// The plugin's entry label, as SyncPluginPaymentMethods stores it.
	const label = "Card (Demo terminal)"
	if _, err := rig.dp.Db.Exec(`INSERT INTO payment_methods (id, name, type, is_active, plugin_id)
	          VALUES ('demopay', ?, 'card', 1, 'com.universaltill.payment-demo')
	          ON CONFLICT(id) DO UPDATE SET name = excluded.name`, label); err != nil {
		t.Fatal(err)
	}
	rig.sell(t, `[{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	cash := httpx.T("en", "tender.cash")

	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	page := get("/refund/" + receipt)
	for _, want := range []string{`value="cash">` + cash + `</option>`, `value="demopay" selected>` + label + `</option>`} {
		if !strings.Contains(page, want) {
			t.Errorf("refund method list lacks %q", want)
		}
	}
	for _, raw := range []string{`>cash</option>`, `>demopay</option>`} {
		if strings.Contains(page, raw) {
			t.Errorf("refund method list shows the raw id %q", raw)
		}
	}

	rig.refund(t, receipt)
	var ret string
	if err := rig.dp.Db.QueryRow(`SELECT receipt_no FROM sales WHERE sale_type = 'return' ORDER BY rowid DESC LIMIT 1`).Scan(&ret); err != nil {
		t.Fatal(err)
	}
	// Turned off after the refund: history keeps the name.
	if _, err := rig.dp.Db.Exec(`UPDATE payment_methods SET is_active = 0 WHERE id = 'demopay'`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/journal/" + ret, "/journal/" + receipt} {
		detail := get(path)
		for _, want := range []string{`<span class="tag">` + label + `</span>`, `<strong>` + label + `</strong>`} {
			if !strings.Contains(detail, want) {
				t.Errorf("%s lacks %q", path, want)
			}
		}
		for _, raw := range []string{`<span class="tag">demopay</span>`, `<strong>demopay</strong>`} {
			if strings.Contains(detail, raw) {
				t.Errorf("%s shows the raw id %q", path, raw)
			}
		}
	}
}
