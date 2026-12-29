package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A German receipt must carry the full name and address of the seller, so real
// sales go on only when both are entered, and neither can be emptied while real
// sales are on (KassenSichV section 6 number 1; ut-docs#8922).
func TestRealSales_NeedTheShopsNameAndAddress(t *testing.T) {
	for name, c := range map[string]struct {
		seller, address string
		ok              bool
	}{"both": {"Example Trading GmbH", "Example Street 1", true}, "no name": {" ", "Example Street 1", false}, "no address": {"Example Trading GmbH", "", false}} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			registerSettings(e.mux, e.dp)
			registerInvoices(e.mux, e.dp)
			allowRealSigning(t, e.dp)
			e.set(t, keyInvoiceSellerName, c.seller)
			e.set(t, keyInvoiceSellerAddress, c.address)
			rec := e.do(t, "POST", "/api/settings/upsert", url.Values{"key": {fiscal.KeySystemOfRecord}, "value": {"true"}, "override_pin": {cnOwnerPIN}})
			on := e.get(t, fiscal.KeySystemOfRecord) == "true"
			if on != c.ok || (!c.ok && !strings.Contains(rec.Body.String(), "full name and address")) {
				t.Fatalf("on %v, want %v: %d %s", on, c.ok, rec.Code, rec.Body.String())
			}
			if !c.ok {
				return
			}
			form := url.Values{"seller_name": {"Example Trading GmbH"}, "seller_address": {""}, "override_pin": {cnOwnerPIN}}
			if rec = e.do(t, http.MethodPost, "/api/settings/invoice", form); rec.Code != http.StatusConflict || e.get(t, keyInvoiceSellerAddress) != "Example Street 1" {
				t.Errorf("address emptied while real sales are on: %d %s", rec.Code, rec.Body.String())
			}
			for _, k := range []string{keyInvoiceSellerName, keyInvoiceSellerAddress} {
				if err := rejectRealSalesOn(context.Background(), e.dp, k, " "); !errors.Is(err, errShopDetailsMissing) {
					t.Errorf("%s emptied by another writer: %v", k, err)
				}
			}
			e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
			if err := rejectRealSalesOn(context.Background(), e.dp, keyInvoiceSellerAddress, ""); err != nil {
				t.Errorf("another market: %v", err)
			}
		})
	}
}
