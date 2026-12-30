package pages

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// maxKioskBarcode bounds an anonymous code; the longest symbology a shop
// reader sends (GS1-128) has 48 characters.
const maxKioskBarcode = 64

// registerSelfOrderBarcode adds POST /api/self-order/barcode: a barcode reader
// on the kiosk (web/public/kiosk-scan.js). Only an exact code finds an item;
// like the grid's own scan it never applies a promo code, a voucher, a
// customer card or a refund. An item with options is not added: the page opens
// the options window its tile opens.
func registerSelfOrderBarcode(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/self-order/barcode", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		eng := selfOrderEngine(d, r)
		if !kioskBasketEdit(w, r, d, eng) {
			return
		}
		defer eng.EndBasketEdit()
		say := func(key string) {
			renderKioskCartWithMessage(w, r, d, eng, httpx.T(httpx.ResolveLocale(w, r), key))
		}
		code := strings.TrimSpace(r.PostForm.Get("code"))
		if code == "" || len(code) > maxKioskBarcode {
			say("selforder.barcode.unknown")
			return
		}
		base, ok := eng.ResolveExact(code)
		if !ok || base.ItemID == "" {
			say("selforder.barcode.unknown")
			return
		}
		groups, err := data.NewModifierRepo(d.Db).ResolveGroupsForItem(r.Context(), base.ItemID)
		choose := len(groups) > 0
		if err == nil && !choose && base.VariantID == "" && !base.QtyFromCode {
			variants, vErr := data.NewCatalogRepo(d.Db).ItemVariantsFor(r.Context(), base.ItemID)
			choose, err = len(sellableVariants(variants)) > 0, vErr
		}
		if err != nil {
			logging.L().Warnf("kiosk barcode: options: %v", err)
			say("modifiers.variant_unavailable")
			return
		}
		if choose {
			if b, err := json.Marshal(map[string]any{"ut-kiosk-options": map[string]string{"item": base.ItemID, "code": code}}); err == nil {
				w.Header().Set("HX-Trigger", string(b))
			}
			renderKioskCart(w, r, d, eng)
			return
		}
		if _, found, _ := eng.ScanQtyWithResult(code, 1); !found {
			say("selforder.barcode.unknown")
			return
		}
		renderKioskCart(w, r, d, eng)
	})
}
