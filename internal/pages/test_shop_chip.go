package pages

import (
	"context"
	"net/http"

	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ADR-0204 (ut-docs#6739): a shop the cloud marks as a test (sandbox) shop
// shows a persistent, non-dismissible TEST banner above every page, the sale
// screen included, so nobody mistakes sandbox money for real money. Read from
// the cached entitlement flag (entitlement.test_shop), never from a URL
// parameter. Display only: never a sale gate. No provider name in core.

func registerTestShopChip(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/test-shop-chip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		text, title := "", ""
		switch {
		case d == nil || d.Settings == nil:
		case entitlement.TestShop(r.Context(), d.Settings):
			text, title = "test_mode.banner", "test_mode.banner_title"
		case noRealSales(r.Context(), d):
			text, title = "fiscal.real_sales_off.banner", "fiscal.real_sales_off.banner_title"
			if ok, err := fiscal.RealSalesAllowed(r.Context(), fiscalSettingsReader(d), d.CurrentState().Country); err == nil && !ok {
				title = "fiscal.real_sales_off.banner_title_switch"
			}
		}
		if text == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		httpx.RenderPartial("ui/partials/test_shop_chip.html", map[string]any{
			"text":  httpx.T(locale, text),
			"title": httpx.T(locale, title),
		})(w, r)
	})
}

// noRealSales: a till in a market with a signing duty that has "real sales"
// off (ADR-0241 point 6). A failed read shows the notice.
func noRealSales(ctx context.Context, d *common.Deps) bool {
	if !signingProviderMarket(d) {
		return false
	}
	v, _, err := fiscalSettingsReader(d).Get(ctx, fiscal.KeySystemOfRecord)
	return err != nil || !formFlagTruthy(v)
}
