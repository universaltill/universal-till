package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The online order alert (ut-docs#4947, #4724): on the main till, a web shop
// order nobody has handled is pinned in the strip at the top of every staff
// screen, and a new one sounds once. It reads local data only, so it works
// offline, and names the order number only, never a customer.

// webOrderAlertKey is this till's switch; anything but "true" is off.
const webOrderAlertKey = "channel_orders.alert"

func onlineOrderAlertOn(r *http.Request, d *common.Deps) bool {
	v, _, _ := d.Settings.Get(r.Context(), webOrderAlertKey)
	return v == "true"
}

func addOnlineOrderAlert(r *http.Request, d *common.Deps, s *deliveryStrip) error {
	// Only a till that can answer an order pins it (channelActionsHere).
	if !onlineOrderAlertOn(r, d) || !channelActionsHere(r.Context(), d) {
		return nil
	}
	w, err := data.NewChannelOrdersRepo(d.Db).OnlineOrdersWaiting(r.Context())
	if err != nil {
		return err
	}
	s.Web = w
	if w.Count > 0 && canPerform(d, r, "reports") {
		s.WebURL = "/channel-orders"
		if w.Count == 1 {
			s.WebURL += "/" + w.ID
		}
	}
	return nil
}

// registerOnlineOrderAlert mounts POST /ui/channel-orders/alert, the switch on
// the Online orders page (who may change this till's settings).
func registerOnlineOrderAlert(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /ui/channel-orders/alert", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) || !canPerform(d, r, "settings") {
			httpx.RenderError(w, r, http.StatusForbidden, "channel_orders.error.actions_not_here", nil)
			return
		}
		v := "false"
		if r.FormValue("alert") == "on" {
			v = "true"
		}
		if err := d.Settings.Set(r.Context(), webOrderAlertKey, v); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", err)
			return
		}
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusOK)
	})
}
