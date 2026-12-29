package pages

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/ui"
)

// Sale-screen customer picker (ut-docs#8120, slice 2): search by name or
// phone, quick-add, attach and detach. Attaching is a sale action like
// scanning a customer card, so any signed-in till user may do it; the search
// returns only a name and the last digits of a phone (never email, address
// or notes), needs two characters and caps the rows, so a cashier cannot list
// the customer base. Adding a customer at the till needs data_management, or
// the shop's switch customers.cashier_quick_add (ON for a service shop).

const (
	quickAddPerHour = 30 // a cashier may add this many customers an hour
	typeService     = "service"
)

// quickAddLimiter bounds cashier quick-adds per user per hour (in memory;
// a restart resets it, which is fine for a brake against a script).
type quickAddLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func (l *quickAddLimiter) allow(user string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	keep := l.hits[user][:0]
	for _, t := range l.hits[user] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= quickAddPerHour {
		l.hits[user] = keep
		return false
	}
	l.hits[user] = append(keep, now)
	return true
}

func saleJSON(w http.ResponseWriter, status int, payload any, errCode string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	var e any
	if errCode != "" {
		e = errCode
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": payload, "error": e})
}

// cashierQuickAddOn reads the switch; unset means "on only for a service shop"
// (the template seeds it, so an unset value is a shop that never had one).
func cashierQuickAddOn(d *common.Deps, r *http.Request) bool {
	return cashierQuickAdd(r.Context(), d)
}

func cashierQuickAdd(ctx context.Context, d *common.Deps) bool {
	v, ok, _ := d.Settings.Get(ctx, data.KeyCashierQuickAdd)
	if ok {
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	t, _, _ := d.Settings.Get(ctx, common.KeyShopType)
	return t == typeService
}

func registerCustomersSale(mux *http.ServeMux, d *common.Deps, repo *data.POSRepo) {
	limiter := &customerAdds
	replica := func(r *http.Request) bool { return d.SyncPrimaryURL(r.Context()) != "" }

	mux.HandleFunc("GET /api/customers/search", func(w http.ResponseWriter, r *http.Request) {
		rows, err := repo.SearchCustomersForSale(r.Context(), r.URL.Query().Get("q"))
		if err != nil {
			saleJSON(w, http.StatusInternalServerError, nil, "server")
			return
		}
		out := make([]map[string]string, 0, len(rows))
		for _, c := range rows {
			out = append(out, map[string]string{"id": c.ID, "name": c.Name, "phone_tail": c.PhoneTail})
		}
		saleJSON(w, http.StatusOK, map[string]any{"customers": out, "can_add": !replica(r) && (canPerform(d, r, customersAction) || cashierQuickAddOn(d, r))}, "")
	})

	mux.HandleFunc("POST /api/customers/quick-add", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			saleJSON(w, http.StatusForbidden, nil, "forbidden")
			return
		}
		if replica(r) {
			saleJSON(w, http.StatusConflict, nil, "replica_use_primary")
			return
		}
		manager := canPerform(d, r, customersAction)
		if !manager && !cashierQuickAddOn(d, r) {
			saleJSON(w, http.StatusForbidden, nil, "forbidden")
			return
		}
		actor := getSessionUserID(r)
		if !manager && !limiter.allow(actor, time.Now()) {
			saleJSON(w, http.StatusTooManyRequests, nil, "rate_limited")
			return
		}
		_ = r.ParseForm()
		// A cashier supplies name, phone and email only: never address,
		// postcode or consent (those need the Customers page).
		clean, err := data.CustomerInput{Name: r.PostFormValue("name"), Phone: r.PostFormValue("phone"), Email: r.PostFormValue("email")}.Clean()
		var fe *data.CustomerFieldError
		if errors.As(err, &fe) {
			saleJSON(w, http.StatusBadRequest, nil, "invalid_"+fe.Field)
			return
		}
		if r.PostFormValue("confirm_duplicate") != "1" {
			dups, derr := repo.FindCustomerDuplicates(r.Context(), clean, "")
			if derr != nil {
				saleJSON(w, http.StatusInternalServerError, nil, "server")
				return
			}
			if len(dups) > 0 {
				list := make([]map[string]string, 0, len(dups))
				for _, h := range dups {
					list = append(list, map[string]string{"id": h.ID, "name": h.Name, "phone_tail": h.PhoneTail})
				}
				saleJSON(w, http.StatusConflict, map[string]any{"duplicates": list}, "duplicate_customer")
				return
			}
		}
		id, err := repo.CreateCustomer(r.Context(), clean, actor, data.CustomerSourceSaleScreen)
		if err != nil {
			saleJSON(w, http.StatusInternalServerError, nil, "server")
			return
		}
		customerRecents.add(actor, id, time.Now())
		saleJSON(w, http.StatusOK, map[string]string{"id": id, "name": clean.Name}, "")
	})

	// The shop's switch (a manager, on the main or a standalone till).
	mux.HandleFunc("POST /ui/customers/quick-add-setting", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !requirePage(d, w, r, customersAction) {
			return
		}
		if replica(r) {
			http.Redirect(w, r, "/customers?qa=customers.error.replica_use_primary", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		value := "false"
		if r.PostFormValue("enabled") == "true" {
			value = "true"
		}
		elev := elevationCheck{Outcome: allowed, ActorID: getSessionUserID(r)}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.KeyCashierQuickAdd: value}); err != nil {
			http.Redirect(w, r, "/customers?qa=customers.quickadd.saved_failed", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/customers", http.StatusSeeOther)
	})

	// attach and detach answer with the re-rendered basket, like a scan.
	basketReply := func(w http.ResponseWriter, r *http.Request, mutate func() (toastKey string)) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
		w.Header().Set("Cache-Control", "no-store")
		// A basket edit while a tender runs is refused, like a scan (ut-docs#6909).
		if !d.Engine.BeginBasketEdit() {
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.tender.scan_refused")
			b.ToastLevel = "error"
			_ = basketView.Render(w, &b)
			return
		}
		defer d.Engine.EndBasketEdit()
		key := mutate()
		b := d.Engine.Basket()
		if key != "" {
			b.ToastMessage = httpx.T(locale, key)
			b.ToastLevel = "error"
		}
		_ = basketView.Render(w, &b)
	}
	mux.HandleFunc("POST /api/basket/customer", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		id := strings.TrimSpace(r.PostFormValue("customer_id"))
		basketReply(w, r, func() string {
			name, err := repo.CustomerName(r.Context(), id)
			if err != nil || name == "" {
				return "customers.picker.not_found"
			}
			d.Engine.SetCustomer(id, name)
			customerRecents.add(getSessionUserID(r), id, time.Now())
			return ""
		})
	})

	// Owner 2026-12-16: the customer field's "Recent" list: this user's last
	// picks or adds of the past 24 hours (at most five; never a browse of the
	// base), name and phone tail only.
	mux.HandleFunc("GET /api/customers/recent", func(w http.ResponseWriter, r *http.Request) {
		out := []map[string]string{}
		for _, id := range customerRecents.list(getSessionUserID(r), time.Now()) {
			c, ok, err := repo.CustomerPickInfo(r.Context(), id)
			if err != nil {
				saleJSON(w, http.StatusInternalServerError, nil, "server")
				return
			}
			if ok {
				out = append(out, map[string]string{"id": c.ID, "name": c.Name, "phone_tail": c.PhoneTail})
			}
		}
		saleJSON(w, http.StatusOK, map[string]any{"customers": out, "can_add": customerCanAdd(d, r)}, "")
	})
	// The field records a pick (a customer the search just showed this user),
	// so its customer card may be read like the basket's own customer.
	mux.HandleFunc("POST /api/customers/recent", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			saleJSON(w, http.StatusForbidden, nil, "forbidden")
			return
		}
		_ = r.ParseForm()
		id := strings.TrimSpace(r.PostFormValue("customer_id"))
		c, ok, err := repo.CustomerPickInfo(r.Context(), id)
		switch {
		case err != nil:
			saleJSON(w, http.StatusInternalServerError, nil, "server")
		case !ok:
			saleJSON(w, http.StatusNotFound, nil, "not_found")
		default:
			customerRecents.add(getSessionUserID(r), c.ID, time.Now())
			saleJSON(w, http.StatusOK, map[string]string{"id": c.ID, "name": c.Name, "phone_tail": c.PhoneTail}, "")
		}
	})
	// A sell-screen overlay's set_customer candidate (design S4): core
	// signed it for exactly (plugin, customer); the operator's tap puts that
	// customer on the sale (replacing one, like the picker). The plugin must
	// still be active and hold customers:pick.
	mux.HandleFunc("POST /api/pos/plugin-view/customer", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, pluginViewPickMaxBytes)
		if err := r.ParseForm(); err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		pluginID, customer := r.PostForm.Get("plugin"), r.PostForm.Get("customer")
		if pluginID == "" || customer == "" || !hmac.Equal([]byte(r.PostForm.Get("sig")), []byte(overlayCustomerSig(pluginID, customer))) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		if !pluginHoldsCustomersPick(r.Context(), d, pluginID) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		basketReply(w, r, func() string {
			if !attachPluginCustomer(r, d, pluginID, customer, true) {
				return "customers.picker.not_found"
			}
			return ""
		})
	})
	mux.HandleFunc("DELETE /api/basket/customer", func(w http.ResponseWriter, r *http.Request) {
		basketReply(w, r, func() string { d.Engine.SetCustomer("", ""); return "" })
	})
}
