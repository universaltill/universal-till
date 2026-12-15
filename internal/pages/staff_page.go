package pages

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/ui"
)

// registerStaffPage wires Settings > Staff (ut-docs#7941): the shop's roster
// of staff (names only, NOT till users) and the shop-wide switch "ask who
// did it when an item is added". Manager/admin only ("settings" action), like
// the tables and registers pages. Plain forms, 303 back to the page.
func registerStaffPage(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewStaffRepo(d.Db)
	settings := data.NewSettingsRepo(d.Db)

	gate := func(w http.ResponseWriter, r *http.Request) bool {
		if !canPerform(d, r, "settings") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return false
		}
		return true
	}
	back := func(w http.ResponseWriter, r *http.Request, errKey string) {
		target := "/settings/staff"
		if errKey != "" {
			target += "?err=" + errKey
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
	errKeyFor := func(err error) string {
		switch {
		case errors.Is(err, data.ErrStaffNameEmpty):
			return "staffroster.error.name_empty"
		case errors.Is(err, data.ErrStaffNameTooLong):
			return "staffroster.error.name_too_long"
		case errors.Is(err, data.ErrStaffNameTaken):
			return "staffroster.error.name_taken"
		case errors.Is(err, data.ErrStaffRosterFull):
			return "staffroster.error.roster_full"
		case errors.Is(err, data.ErrStaffNotFound):
			return "staffroster.error.not_found"
		}
		return "staffroster.error.save_failed"
	}

	mux.HandleFunc("GET /settings/staff", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		rows, err := repo.List(r.Context(), false)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "staffroster.error.load_failed", err)
			return
		}
		asks, _ := settings.ShopAsksStaff(r.Context())
		httpx.Render("ui/pages/staff.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "staffroster.title"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"staff":     rows,
			"asks":      asks,
			"errKey":    httpx.QueryErrKey(r),
			"maxName":   data.MaxStaffNameRunes,
		})(w, r)
	})

	mux.HandleFunc("POST /settings/staff", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		_ = r.ParseForm()
		if _, err := repo.Create(r.Context(), r.FormValue("name")); err != nil {
			back(w, r, errKeyFor(err))
			return
		}
		back(w, r, "")
	})

	mux.HandleFunc("POST /settings/staff/{id}/rename", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		_ = r.ParseForm()
		if err := repo.Rename(r.Context(), r.PathValue("id"), r.FormValue("name")); err != nil {
			back(w, r, errKeyFor(err))
			return
		}
		back(w, r, "")
	})

	mux.HandleFunc("POST /settings/staff/{id}/active", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		_ = r.ParseForm()
		on, _ := strconv.ParseBool(r.FormValue("active"))
		if err := repo.SetActive(r.Context(), r.PathValue("id"), on); err != nil {
			back(w, r, errKeyFor(err))
			return
		}
		back(w, r, "")
	})

	mux.HandleFunc("POST /settings/staff/ask", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		_ = r.ParseForm()
		on, _ := strconv.ParseBool(r.FormValue("enabled"))
		// The switch is the shop's (ShopWideSettingPrefixes): on an
		// additional till it goes through the main till, and nothing is
		// written here when the main till is away or refuses — the receipt
		// designer's rule (ut-docs#2979). The gate above is the whole
		// authorization, so the session user travels as an allowed actor.
		elev := elevationCheck{Outcome: allowed, ActorID: getSessionUserID(r)}
		value := strconv.FormatBool(on)
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.KeyAskStaff: value}); err != nil {
			if se, ok := settingsSyncFailure(err); ok {
				back(w, r, settingsSyncMessageKey(se))
				return
			}
			back(w, r, "staffroster.error.save_failed")
			return
		}
		_ = data.NewPOSRepo(d.Db).InsertAudit(r.Context(), nil, getSessionUserID(r), "settings", "staff", "staff_ask_changed",
			map[string]string{"key": data.KeyAskStaff, "value": value}, time.Now().UTC().Format(time.RFC3339), "")
		back(w, r, "")
	})
}

// resolveLineStaff decides, for one add of item base, whether the cashier must
// be asked who did it, and resolves a staff member already chosen.
//
//   - chosenID names an active staff member: that member is returned, asked
//     false (the add goes ahead with them).
//   - skip: the add goes ahead with nobody.
//   - otherwise asked is true exactly when the rule says ask (the item's own
//     setting wins, else the shop's) and the roster has an active member.
//
// Any lookup error fails open (no ask): a sale is never blocked by this.
func resolveLineStaff(ctx context.Context, d *common.Deps, base pos.BasketLine, chosenID string, skip bool) (staff pos.LineStaff, asked bool) {
	repo := data.NewStaffRepo(d.Db)
	if chosenID != "" {
		if s, err := repo.Get(ctx, chosenID); err == nil && s.Active {
			return pos.LineStaff{ID: s.ID, Name: s.Name}, false
		}
		// An unknown or deactivated id (a stale popup): ask again.
	} else if skip {
		return pos.LineStaff{}, false
	}
	override, err := repo.ItemAskStaff(ctx, base.ItemID)
	if err != nil {
		return pos.LineStaff{}, false
	}
	shopAsks, err := data.NewSettingsRepo(d.Db).ShopAsksStaff(ctx)
	if err != nil {
		return pos.LineStaff{}, false
	}
	active, err := repo.List(ctx, true)
	if err != nil {
		return pos.LineStaff{}, false
	}
	return pos.LineStaff{}, data.ShouldAskStaff(override, shopAsks, len(active))
}

// registerLineStaff wires changing the staff on a line already in the basket
// (ut-docs#7941): GET /ui/pos/line-staff?key= shows the picker for that line,
// POST /api/pos/line-staff {key, staff_id} sets it (empty staff_id clears it)
// and answers with the basket, like every other basket edit.
func registerLineStaff(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewStaffRepo(d.Db)

	mux.HandleFunc("GET /ui/pos/line-staff", func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.URL.Query().Get("key"))
		var line *pos.BasketLine
		for _, l := range d.Engine.Lines() {
			if l.LineKey == key {
				l := l
				line = &l
				break
			}
		}
		staff, err := repo.List(r.Context(), true)
		if line == nil || err != nil || len(staff) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("HX-Trigger-After-Swap", "open-modifier-modal")
		httpx.RenderPartial("ui/partials/staff_picker.html", map[string]any{
			"ItemName": line.Name, "LineKey": key, "Staff": staff,
		})(w, r)
	})

	mux.HandleFunc("POST /api/pos/line-staff", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		locale := httpx.ResolveLocale(w, r)
		basketView, _ := ui.NewBasketView(httpx.FuncsFor(locale))
		render := func(b *pos.Basket) { _ = basketView.Render(w, b) }
		if !d.Engine.BeginBasketEdit() {
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.tender.scan_refused")
			b.ToastLevel = "error"
			render(&b)
			return
		}
		if tillRestartRefusesEdit(d) { // ut-docs#8118: same refusal as basketEdit
			b := d.Engine.Basket()
			b.ToastMessage = httpx.T(locale, "pos.basket.till_restarting")
			b.ToastLevel = "error"
			render(&b)
			return
		}
		defer d.Engine.EndBasketEdit()
		var st pos.LineStaff
		if id := strings.TrimSpace(r.Form.Get("staff_id")); id != "" {
			s, err := repo.Get(r.Context(), id)
			if err != nil || !s.Active {
				b := d.Engine.Basket()
				b.ToastMessage = httpx.T(locale, "staffroster.error.not_found")
				b.ToastLevel = "error"
				render(&b)
				return
			}
			st = pos.LineStaff{ID: s.ID, Name: s.Name}
		}
		b, _ := d.Engine.SetLineStaff(strings.TrimSpace(r.Form.Get("key")), st)
		render(b)
	})
}

// registerItemAskStaff serves the item form's current "ask who did it" value
// (ut-docs#7941): {"value": ""|"1"|"0"}, "" meaning follow the shop setting.
func registerItemAskStaff(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /api/catalog/item/ask-staff", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") && !canPerform(d, r, "catalog_management") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		v, err := data.NewStaffRepo(d.Db).ItemAskStaff(r.Context(), strings.TrimSpace(r.URL.Query().Get("id")))
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		out := ""
		if v != nil {
			out = "0"
			if *v {
				out = "1"
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"value":"` + out + `"}`))
	})
}
