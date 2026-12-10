package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/entitlement"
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
		if d == nil || d.Settings == nil || !entitlement.TestShop(r.Context(), d.Settings) {
			w.WriteHeader(http.StatusOK)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		httpx.RenderPartial("ui/partials/test_shop_chip.html", map[string]any{
			"text":  httpx.T(locale, "test_mode.banner"),
			"title": httpx.T(locale, "test_mode.banner_title"),
		})(w, r)
	})
}
