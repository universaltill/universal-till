package pages

import (
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// registerChannelOrdersPage serves "Online orders" (ADR-0169 §9,
// ut-docs#4768): orders taken at a web shop or marketplace and recorded on
// this (main) till by a channel_order directive. The cloud owns the order
// status: the page shows what was recorded here, and staff on the main till
// queue accept/pick/pack/ship/cancel actions (channel_order_actions.go) that
// the sync tick uploads. A queued action is a chip, never a status change.
//
// These are not till sales: they are in no drawer, Z report or fiscal journal.
// Gated on the "reports" action like Reports (a cashier is sale-only,
// ut-docs#3079): hidden from the launcher AND refused here with 403.
func registerChannelOrdersPage(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewChannelOrdersRepo(d.Db)

	mux.HandleFunc("GET /channel-orders", func(w http.ResponseWriter, r *http.Request) {
		hasDelivery, _ := repo.HasDeliveryOrders(r.Context())
		canSeeAll := canPerform(d, r, "reports")
		// ut-docs#1418: the website orders board is floor work too.
		hasWebsite := onlineOrdersOffered(r.Context(), d)
		view := r.URL.Query().Get("view")
		if hasWebsite && (view == "website" || (view == "" && !canSeeAll)) {
			locale := httpx.ResolveLocale(w, r)
			board, err := buildOnlineOrdersBoard(r.Context(), d, r, locale)
			deliveryNoStore(w)
			if err != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", err)
				return
			}
			httpx.Render("ui/pages/channel_orders.html", map[string]any{
				"title":       httpx.T(locale, "online_orders.title"),
				"theme":       d.ResolvedTheme(r),
				"menuItems":   d.MenuSnapshot(),
				"View":        "website",
				"ShowSwitch":  true,
				"HasDelivery": hasDelivery,
				"HasWebsite":  true,
				"CanSeeAll":   canSeeAll,
				"Website":     board,
			})(w, r)
			return
		}
		// ut-docs#7486: the delivery board is floor work like the delivery
		// API's taps (every signed-in role; the auth middleware has already
		// required a session). The list of all orders keeps its gate.
		if view == "delivery" {
			locale := httpx.ResolveLocale(w, r)
			board, err := buildDeliveryBoard(r.Context(), d, r, locale)
			deliveryNoStore(w)
			if err != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", err)
				return
			}
			httpx.Render("ui/pages/channel_orders.html", map[string]any{
				"title":       httpx.T(locale, "page.title.delivery_board"),
				"theme":       d.ResolvedTheme(r),
				"menuItems":   d.MenuSnapshot(),
				"View":        "delivery",
				"ShowSwitch":  true,
				"HasDelivery": true,
				"HasWebsite":  hasWebsite,
				"CanSeeAll":   canSeeAll,
				"Board":       board,
			})(w, r)
			return
		}
		if !requirePage(d, w, r, "reports") {
			return
		}
		orders, err := repo.List(r.Context(), 200)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", err)
			return
		}
		httpx.Render("ui/pages/channel_orders.html", map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "page.title.channel_orders"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"View":        "",
			"ShowSwitch":  hasDelivery || hasWebsite,
			"HasDelivery": hasDelivery,
			"HasWebsite":  hasWebsite,
			"CanSeeAll":   canSeeAll,
			"Orders":      orders,
			"AlertOn":     onlineOrderAlertOn(r, d),
			"CanSetAlert": channelActionsHere(r.Context(), d) && canPerform(d, r, "settings"),
		})(w, r)
	})

	mux.HandleFunc("GET /channel-orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "reports") {
			return
		}
		// The till enforces the delivery-note deadline itself before it shows
		// a note (legal review R3a); a failure is logged without note text.
		if _, err := data.EraseExpiredDeliveryNotesNow(r.Context(), d.Db); err != nil {
			logging.L().Warnf("channel order page: note erasure failed: %v", err)
		}
		o, ok, err := repo.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", err)
			return
		}
		if !ok {
			httpx.RenderError(w, r, http.StatusNotFound, "channel_orders.error.not_found", nil)
			return
		}
		if o.Note != "" || hasLineNote(o) {
			_ = repo.MarkDeliveryNoteViewed(r.Context(), o.ID, time.Now())
		}
		view, err := channelOrderDetailData(r.Context(), d, r, o, "", "", "", channelFormValues{})
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", err)
			return
		}
		httpx.Render("ui/pages/channel_order_detail.html", view)(w, r)
	})

	registerChannelOrderActions(mux, d, repo)
}
