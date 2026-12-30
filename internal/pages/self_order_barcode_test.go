package pages

import (
	"html"
	"net/http"
	"strings"
	"testing"
)

// A barcode reader on the kiosk: a known code adds its item, any other says so
// and leaves the basket alone.
func TestKioskBarcode(t *testing.T) {
	dp, mux := kioskGateSetup(t, "false") // basket already holds one 5000001
	if rec := kioskPost(mux, "/api/self-order/barcode", "code=5000001"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Flat White") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if l := dp.KioskEngine.Lines(); len(l) != 1 || l[0].Qty != 2 {
		t.Fatalf("lines = %+v, want one with quantity 2", l)
	}
	if n := len(dp.Engine.Lines()); n != 0 {
		t.Fatalf("the cashier's basket has %d lines", n)
	}
	for _, code := range []string{"", "9999999", "Flat", strings.Repeat("5", 200)} {
		rec := kioskPost(mux, "/api/self-order/barcode", "code="+code)
		if !strings.Contains(html.UnescapeString(rec.Body.String()), enText(t, "selforder.barcode.unknown")) {
			t.Errorf("code %.20q: %s", code, rec.Body.String())
		}
	}
	if l := dp.KioskEngine.Lines(); len(l) != 1 || l[0].Qty != 2 {
		t.Fatalf("an unknown code changed the basket: %+v", l)
	}
}
