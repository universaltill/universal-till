package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The website orders board, /channel-orders?view=website. It uses the
// delivery board's card styles and countdown (delivery.js); waiting orders
// also show in the strip on every screen (buildDeliveryStrip).

// soldOutHour: "sold out today" ends at this hour of the next morning, so a
// bar that sells past midnight does not get the item back mid-evening.
const soldOutHour = 4

type onlineOrderCard struct {
	ID            string
	Lines         []data.KioskCounterOrderLine
	Total         money.Money
	Currency      string
	AcceptByMS    int64
	RemainingText string
	Urgent        bool
	DisplayNo     string
	ReadyText     string
	Ready         bool
	NotSent       bool
	ToldExpired   bool // the cloud refused the accept: the customer read "not accepted" (review H2)
}

type onlineOrdersBoard struct {
	ServerNowMS           int64
	Enabled, CanEnable    bool
	CanManage             bool
	Paused                bool
	WebsiteOnly           bool // paused from the website only (review H1)
	Limited               bool // the cloud refuses new website orders: the shop's limit is reached (review N1)
	PausedText            string
	Silent                bool
	Waiting, InProgress   []onlineOrderCard
	SoldOut               []data.AvailabilityItem
	DefaultMinutes        int64
	Presets, PausePresets []int64
	Reasons               []string
	JS                    deliveryJSText
}

func buildOnlineOrdersBoard(ctx context.Context, d *common.Deps, r *http.Request, locale string) (onlineOrdersBoard, error) {
	now := deliveryUINow()
	avail := data.NewDeliveryAvailabilityRepo(d.Db)
	st, err := avail.Service(ctx)
	if err != nil {
		return onlineOrdersBoard{}, err
	}
	b := onlineOrdersBoard{ServerNowMS: now.UnixMilli(), Enabled: onlineOrdersEnabled(ctx, d), CanEnable: canPerform(d, r, "settings"),
		CanManage: canPerform(d, r, "stock_management"), Paused: st.PausedAt(now), DefaultMinutes: onlineOrderPrepMinutes(st),
		Presets: deliveryPrepPresets, PausePresets: []int64{15, 30, 60}, Reasons: onlineOrderRefusals, JS: deliveryJSTextFor(locale)}
	b.Silent = b.Enabled && deliveryTillSilent(ctx, d, now)
	if v, _, _ := d.Settings.Get(ctx, cloudsync.OnlineOrdersLimitedKey); v != "" {
		at, err := time.Parse(time.RFC3339, v)
		b.Limited = err == nil && now.Sub(at) < onlineOrdersLimitShown
	}
	if b.Paused {
		if text, _, ok := deliveryClock(locale, st.Until, now); ok {
			b.PausedText = text
		}
	} else if web, until := websitePause(ctx, d, now); web {
		b.Paused, b.WebsiteOnly = true, true
		if text, _, ok := deliveryClock(locale, until, now); ok && until != "" {
			b.PausedText = text
		}
	}
	if b.SoldOut, err = avail.SoldOut(ctx, now); err != nil {
		return b, err
	}
	repo := data.NewOnlineOrdersRepo(d.Db)
	waiting, err := repo.Waiting(ctx, now)
	if err != nil {
		return b, err
	}
	for _, o := range waiting {
		c := onlineOrderCardOf(o)
		c.AcceptByMS, c.RemainingText, c.Urgent, _, _ = deliveryCountdown(locale, o.ExpiresAt, now)
		b.Waiting = append(b.Waiting, c)
	}
	open, err := repo.InProgress(ctx)
	if err != nil {
		return b, err
	}
	for _, o := range open {
		c := onlineOrderCardOf(o)
		c.DisplayNo, c.Ready, c.NotSent = o.DisplayNo, o.Stage == data.OnlineOrderReady, !o.Sent
		c.ToldExpired = o.Refusal == data.OnlineOrderToldExpired
		c.ReadyText, _, _ = deliveryClock(locale, o.ReadyAt, now)
		b.InProgress = append(b.InProgress, c)
	}
	return b, nil
}

func onlineOrderCardOf(o data.OnlineOrder) onlineOrderCard {
	c := onlineOrderCard{ID: o.ID, Total: money.FromMinor(o.TotalMinor), Currency: o.Currency}
	if err := json.Unmarshal([]byte(o.PreviewJSON), &c.Lines); err != nil {
		logging.L().Warnf("online order %s: lines not readable: %v", o.ID, err)
	}
	return c
}

// addWebsiteOrders puts the waiting website orders into the alert strip. The
// order with the nearest deadline is the one it names.
func (s *deliveryStrip) addWebsiteOrders(ctx context.Context, d *common.Deps, locale string, now time.Time) error {
	if !onlineOrdersOffered(ctx, d) {
		return nil
	}
	waiting, err := data.NewOnlineOrdersRepo(d.Db).Waiting(ctx, now)
	if err != nil || len(waiting) == 0 {
		return err
	}
	ms, text, urgent, timeUp, none := deliveryCountdown(locale, waiting[0].ExpiresAt, now)
	if s.Count == 0 || s.NoDeadline || ms < s.AcceptByMS {
		s.AcceptByMS, s.RemainingText, s.Urgent, s.TimeUp, s.NoDeadline = ms, text, urgent, timeUp, none
		s.Head = data.DeliveryStripHead{ID: waiting[0].ID}
		s.WebsiteHead = true
		s.BoardURL = "/channel-orders?view=website#online-order-" + waiting[0].ID
	}
	s.Show, s.Busy = true, true
	s.Website = len(waiting)
	s.Count += len(waiting)
	return nil
}

// onlineOrdersOpen answers for every route here: main till, switched on by
// the cloud, and for a write the till's own page.
func onlineOrdersOpen(w http.ResponseWriter, r *http.Request, d *common.Deps) bool {
	deliveryNoStore(w)
	switch {
	case !onlineOrdersOffered(r.Context(), d):
		http.NotFound(w, r)
	case r.Method == http.MethodPost && !sameOriginRequest(r):
		onlineOrdersError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
	default:
		return true
	}
	return false
}

// onlineOrdersGate is onlineOrdersOpen for a route that needs a permission.
func onlineOrdersGate(w http.ResponseWriter, r *http.Request, d *common.Deps, action string) bool {
	if !onlineOrdersOpen(w, r, d) {
		return false
	}
	if !canPerform(d, r, action) {
		onlineOrdersError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
		return false
	}
	return true
}

func onlineOrdersError(w http.ResponseWriter, r *http.Request, status int, key string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<span class="delivery-err" role="alert">%s</span>`, template.HTMLEscapeString(httpx.T(httpx.ResolveLocale(w, r), key)))
}

// onlineOrdersDone answers a tap: the board and the strip fetch themselves.
func onlineOrdersDone(w http.ResponseWriter, r *http.Request, errKey string, err error) {
	switch {
	case err != nil:
		logging.L().Warnf("online orders: %s: %v", logging.MaskPath(r.URL.Path), err)
		onlineOrdersError(w, r, http.StatusInternalServerError, "delivery.err.save_failed")
	case errKey != "":
		onlineOrdersError(w, r, http.StatusConflict, errKey)
	default:
		w.Header().Set("HX-Trigger", "delivery-changed")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
	}
}

// formMinutes reads 1..max minutes from the form.
func formMinutes(r *http.Request, name string, max int64) (int64, bool) {
	m, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue(name)), 10, 64)
	return m, err == nil && m >= 1 && m <= max
}

// registerOnlineOrders adds the board's routes. Answering an order is floor
// work, open to every signed-in role like the delivery board; pausing and
// sold out need stock_management, the shop's own switch needs settings.
func registerOnlineOrders(mux *http.ServeMux, d *common.Deps) {
	avail := data.NewDeliveryAvailabilityRepo(d.Db)
	bad := func(w http.ResponseWriter, r *http.Request) {
		onlineOrdersError(w, r, http.StatusBadRequest, "delivery.err.save_failed")
	}

	mux.HandleFunc("GET /ui/online-orders/board", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersOpen(w, r, d) {
			return
		}
		b, err := buildOnlineOrdersBoard(r.Context(), d, r, httpx.ResolveLocale(w, r))
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", "online-orders-board", err)
			return
		}
		httpx.RenderBlock("ui/pages/channel_orders.html", "online_orders_board", b)(w, r)
	})

	mux.HandleFunc("POST /ui/online-orders/{id}/accept", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersOpen(w, r, d) {
			return
		}
		minutes, ok := formMinutes(r, "minutes", data.DeliveryMaxPrepMinutes)
		if !ok {
			bad(w, r)
			return
		}
		key, err := acceptOnlineOrder(r.Context(), d, r.PathValue("id"), minutes, actorIDFor(r))
		onlineOrdersDone(w, r, key, err)
	})

	mux.HandleFunc("POST /ui/online-orders/{id}/refuse", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersOpen(w, r, d) {
			return
		}
		reason := r.PostFormValue("reason")
		if !slices.Contains(onlineOrderRefusals, reason) {
			bad(w, r)
			return
		}
		key, err := refuseOnlineOrder(r.Context(), d, r.PathValue("id"), reason, actorIDFor(r))
		onlineOrdersDone(w, r, key, err)
	})

	mux.HandleFunc("POST /ui/online-orders/{id}/ready", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersOpen(w, r, d) {
			return
		}
		if _, err := data.NewOnlineOrdersRepo(d.Db).MarkReady(r.Context(), r.PathValue("id"), deliveryUINow()); err != nil {
			onlineOrdersDone(w, r, "", err)
			return
		}
		d.RequestOrderTrackingPush()
		onlineOrdersDone(w, r, "", nil)
	})

	mux.HandleFunc("POST /ui/online-orders/service", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersGate(w, r, d, "stock_management") {
			return
		}
		now := deliveryUINow()
		if r.PostFormValue("scope") == "website" {
			v := ""
			if r.PostFormValue("state") == data.ServicePaused {
				v = "open"
				if r.PostFormValue("minutes") != "" {
					m, ok := formMinutes(r, "minutes", 24*60)
					if !ok {
						bad(w, r)
						return
					}
					v = now.Add(time.Duration(m) * time.Minute).UTC().Format(time.RFC3339)
				}
			}
			err := d.Settings.Set(r.Context(), websitePauseKey, v)
			if err == nil {
				kickCloudSync(d)
			}
			onlineOrdersDone(w, r, "", err)
			return
		}
		st, err := avail.Service(r.Context())
		if err != nil {
			onlineOrdersDone(w, r, "", err)
			return
		}
		st.State, st.Reason, st.Until = data.ServiceOpen, "", ""
		if r.PostFormValue("state") == data.ServicePaused {
			st.State, st.Reason = data.ServicePaused, "busy"
			if r.PostFormValue("minutes") != "" {
				m, ok := formMinutes(r, "minutes", 24*60)
				if !ok {
					bad(w, r)
					return
				}
				st.Until = now.Add(time.Duration(m) * time.Minute).UTC().Format(time.RFC3339)
			}
		}
		if err = avail.SetService(r.Context(), st, actorIDFor(r), now); err == nil {
			kickCloudSync(d)
		}
		onlineOrdersDone(w, r, "", err)
	})

	mux.HandleFunc("POST /ui/online-orders/enabled", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersGate(w, r, d, "settings") {
			return
		}
		v := "off"
		if r.PostFormValue("enabled") == "on" {
			v = "on"
		}
		err := d.Settings.Set(r.Context(), websiteOrdersKey, v)
		if err == nil {
			kickCloudSync(d)
		}
		onlineOrdersDone(w, r, "", err)
	})

	mux.HandleFunc("GET /ui/online-orders/items", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersGate(w, r, d, "stock_management") {
			return
		}
		var items []data.AvailabilityItem
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if q != "" {
			var err error
			if items, err = avail.FindItems(r.Context(), q); err != nil {
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "channel_orders.error.load_failed", "online-orders-items", err)
				return
			}
		}
		httpx.RenderBlock("ui/pages/channel_orders.html", "online_orders_items", map[string]any{"Query": q, "Items": items})(w, r)
	})

	mux.HandleFunc("POST /ui/online-orders/items/{id}/sold-out", func(w http.ResponseWriter, r *http.Request) {
		if !onlineOrdersGate(w, r, d, "stock_management") {
			return
		}
		now, id := deliveryUINow(), r.PathValue("id")
		var err error
		if r.PostFormValue("sold_out") == "1" {
			err = avail.SetItemUnavailable(r.Context(), id, soldOutUntil(now.Local()), actorIDFor(r), now)
		} else {
			err = avail.ClearItemUnavailable(r.Context(), id, actorIDFor(r), now)
		}
		if err == nil {
			kickCloudSync(d)
		}
		onlineOrdersDone(w, r, "", err)
	})
}

func soldOutUntil(local time.Time) time.Time {
	y, m, day := local.Date()
	end := time.Date(y, m, day, soldOutHour, 0, 0, 0, local.Location())
	if !end.After(local) {
		end = time.Date(y, m, day+1, soldOutHour, 0, 0, 0, local.Location())
	}
	return end
}
