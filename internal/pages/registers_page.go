package pages

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/registeraudit"
)

// registerView adds the resolved location display name to data.RegisterAdmin
// for the template -- LocationID alone is a raw UUID (or nil), neither of
// which is fit to render directly. LocationOptions is this row's own
// edit-picker choices: every active location, plus (ut-docs#895) the
// register's current location even if it has since been deactivated, so
// editing never silently drops the row's existing assignment from the list.
// InUse surfaces RegisterInUse (ut-docs#897) as an informational hint only
// -- see the POST .../active handler below for why it must never gate
// deactivation itself.
type registerView struct {
	data.RegisterAdmin
	LocationName    string
	LocationOptions []data.StockLocation
	// LocationValue is LocationID dereferenced to "" when unset, since Go
	// templates can't usefully compare a *string against a string.
	LocationValue string
	InUse         bool
	// Ghost is the register's till and audit verdict (ut-docs#7098).
	Ghost registerGhost
	// CanRetire: a Retire button is offered (primary till, active, not this
	// till's own register, not the last active one). The server still
	// enforces every guard.
	CanRetire bool
	// IsPrimary: this is the main till (the only one that may change registers).
	IsPrimary bool
	// RetireHighlight: its till is gone or replaced and retiring is safe.
	RetireHighlight bool
}

// redirectRegisters/renderRegistersDialogError mirror
// locations_page.go's redirectLocations/renderLocationsDialogError
// (itself mirroring categories_page.go's redirectCategories/
// renderCategoryDialogError) — ut-docs#2185 adopting ut-docs#2010's
// pattern on Registers, the second screen after Locations. See
// redirectLocations's own doc comment for the full reasoning.
func redirectRegisters(w http.ResponseWriter, r *http.Request, target string) {
	if isHtmxDialogRequest(r) {
		w.Header().Set("HX-Redirect", target)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func renderRegistersDialogError(w http.ResponseWriter, r *http.Request, errKey string) {
	if !isHtmxDialogRequest(r) {
		redirectRegisters(w, r, "/registers?err="+errKey)
		return
	}
	msg := httpx.T(httpx.RequestLocale(r), errKey)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusBadRequest)
	httpx.RenderPartial("ui/partials/record_dialog_msg.html", map[string]any{"msg": msg})(w, r)
}

// registerRegisters wires the registers admin page (universaltill/ut-docs#651).
// Manager/admin only, structural mirror of registerLocations
// (locations_page.go). Unlike a stock location, a register with existing
// shift/sale history CAN still be deactivated -- retiring a till keeps its
// history -- so this page only guards the last-active-register case, never
// RegisterInUse. Adopts the record_dialog/list_header pattern (ut-docs#2010)
// as of ut-docs#2185 — see redirectRegisters/renderRegistersDialogError above.
func registerRegisters(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)

	// requireManager gates on the "stock_location_management" action
	// (ut-docs#903, migration 060) via canPerform — see locations_page.go's
	// identical requireManager for the full history (ut-docs#901's
	// UT_AUTH=off fix, then #903's move off the generic "settings" action).
	// Seeded identically to "settings" so no existing till's access
	// changes.
	requireManager := func(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
		if !canPerform(d, r, "stock_location_management") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return auth.User{}, false
		}
		u, _ := auth.FromContext(r.Context())
		return u, true
	}

	audit := func(r *http.Request, actorID, targetID, action string) {
		now := time.Now().UTC().Format(time.RFC3339)
		_ = posRepo.InsertAudit(r.Context(), nil, actorID, "register", targetID, action, nil, now, "")
	}

	// requirePrimary gates every mutation (create/rename/activate) on this
	// till being the primary (ut-docs#1590). registers is now synced
	// shop-wide (sync_admin_repo.go's adminTables) via a one-way
	// primary-wins pull, so a write accepted on a satellite would silently
	// vanish (a new row deleted, an edit reverted) on the very next admin
	// pull -- refuse it up front instead, with a clear localized message,
	// same pattern as plugins_store_page.go's replica_use_primary gate.
	requirePrimary := func(w http.ResponseWriter, r *http.Request) bool {
		if d.SyncPrimaryURL(r.Context()) != "" {
			renderRegistersDialogError(w, r, "registers.error.replica_use_primary")
			return false
		}
		return true
	}

	renderRegisters := func(w http.ResponseWriter, r *http.Request, errKey string) {
		regs, err := posRepo.ListRegistersForAdmin(r.Context())
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		// Name-resolution uses every location (including a deactivated one a
		// register might still reference), separately from the create-form
		// picker below, which deliberately only offers active locations.
		allLocs, err := posRepo.ListStockLocations(r.Context())
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		locNames := make(map[string]string, len(allLocs))
		for _, l := range allLocs {
			locNames[l.ID] = l.Name
		}
		locs, err := posRepo.ListActiveStockLocations(r.Context())
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		activeLoc := make(map[string]bool, len(locs))
		for _, l := range locs {
			activeLoc[l.ID] = true
		}
		// ut-docs#4022: active registers first, inactive ones grouped
		// under them (leftovers from retired or unpaired tills), each group
		// keeping ListRegistersForAdmin's name order.
		// ut-docs#7098: the sweep first (default off, throttled, primary only),
		// then the verdicts, so a row retired just now already shows retired.
		primary := d.SyncPrimaryURL(r.Context()) == ""
		if primary && autoRetireSettings(r.Context(), d) {
			rows, cloudOK := mergedTillRows(r.Context(), d, true)
			maybeAutoRetireRegisters(r.Context(), d, rows, cloudOK)
			regs, err = posRepo.ListRegistersForAdmin(r.Context())
			if err != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
				return
			}
		}
		tillRows, _ := mergedTillRows(r.Context(), d, false)
		verdicts, auditRows, verr := registerVerdicts(r.Context(), d, tillRows, time.Now(), 0)
		if verr != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", verr)
			return
		}
		views := make([]registerView, 0, len(regs))
		inactiveViews := make([]registerView, 0)
		for _, reg := range regs {
			v := registerView{RegisterAdmin: reg, LocationOptions: locs, IsPrimary: primary}
			if res, ok := verdicts[reg.ID]; ok {
				v.Ghost = registerGhostFor(res, auditRows[reg.ID])
				v.CanRetire = primary && reg.IsActive && res.State != registeraudit.StateSelf &&
					!(res.State != registeraudit.StateRetired && activeTotal(verdicts) <= 1)
				v.RetireHighlight = v.CanRetire && res.RetireSafe
			}
			if reg.LocationID != nil {
				v.LocationName = locNames[*reg.LocationID]
				v.LocationValue = *reg.LocationID
				if !activeLoc[*reg.LocationID] {
					opts := make([]data.StockLocation, len(locs), len(locs)+1)
					copy(opts, locs)
					v.LocationOptions = append(opts, data.StockLocation{ID: *reg.LocationID, Name: v.LocationName})
				}
			}
			inUse, err := posRepo.RegisterInUse(r.Context(), reg.ID)
			if err != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
				return
			}
			v.InUse = inUse
			if reg.IsActive {
				views = append(views, v)
			} else {
				inactiveViews = append(inactiveViews, v)
			}
		}
		registersData := map[string]any{
			"title":          httpx.T(httpx.RequestLocale(r), "page.title.registers"),
			"theme":          d.ResolvedTheme(r),
			"menuItems":      d.MenuSnapshot(),
			"registers":      views,
			"inactive":       inactiveViews,
			"stockLocations": locs,
			"errKey":         errKey,
			"isPrimary":      primary,
			// ut-docs#7098: the optional auto-retire control and its one-time notice.
			"autoRetire":     autoRetireSettings(r.Context(), d),
			"autoRetireDays": autoRetireDays(r.Context(), d),
			"autoRetireNote": takeAutoRetireNotice(r.Context(), d),
		}
		// ut-docs#2116: /registers is one of the /admin tree's six
		// destinations -- an htmx request from that panel (NOT a stale
		// history restore, see httpx.IsFragmentSwap) gets just the
		// "content" block plus an out-of-band refresh of the tree so its
		// is-current highlight follows the click; a plain browser GET
		// (deep link, or the redirect a mutation falls back to) still gets
		// the exact same full standalone page as before this card.
		if httpx.IsFragmentSwap(w, r) {
			httpx.RenderContentFragment("ui/pages/registers.html", registersData)(w, r)
			writeAdminTreeOOB(w, r, httpx.FuncsFor(httpx.RequestLocale(r)), "/registers", adminTreeGroups(d, r))
			return
		}
		httpx.Render("ui/pages/registers.html", registersData)(w, r)
	}

	mux.HandleFunc("GET /registers", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireManager(w, r); !ok {
			return
		}
		renderRegisters(w, r, httpx.QueryErrKey(r))
	})

	mux.HandleFunc("POST /api/registers", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := requireManager(w, r)
		if !ok {
			return
		}
		if !requirePrimary(w, r) {
			return
		}
		_ = r.ParseForm()
		name := strings.TrimSpace(r.PostFormValue("name"))
		if name == "" {
			renderRegistersDialogError(w, r, "registers.error.required")
			return
		}
		var locationID *string
		if loc := strings.TrimSpace(r.PostFormValue("location_id")); loc != "" {
			locationID = &loc
		}
		id, err := posRepo.CreateRegister(r.Context(), name, locationID)
		if err != nil {
			if errors.Is(err, data.ErrNameInvalidCharacters) {
				renderRegistersDialogError(w, r, "common.error.name_invalid_characters")
				return
			}
			renderRegistersDialogError(w, r, "registers.error.create")
			return
		}
		audit(r, actor.ID, id, "register_create")
		redirectRegisters(w, r, "/registers")
	})

	mux.HandleFunc("POST /api/registers/{id}", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := requireManager(w, r)
		if !ok {
			return
		}
		if !requirePrimary(w, r) {
			return
		}
		id := r.PathValue("id")
		_ = r.ParseForm()
		name := strings.TrimSpace(r.PostFormValue("name"))
		if name == "" {
			renderRegistersDialogError(w, r, "registers.error.required")
			return
		}
		if err := posRepo.RenameRegister(r.Context(), id, name); err != nil {
			if errors.Is(err, data.ErrNameInvalidCharacters) {
				renderRegistersDialogError(w, r, "common.error.name_invalid_characters")
				return
			}
			renderRegistersDialogError(w, r, "registers.error.rename")
			return
		}
		// ut-docs#895: the same form also carries the register's stock
		// location, so a manager can fix a mis-assignment without
		// recreating the register. Empty selection clears it back to
		// unassigned, same convention as create's location_id.
		var locationID *string
		if loc := strings.TrimSpace(r.PostFormValue("location_id")); loc != "" {
			locationID = &loc
		}
		if err := posRepo.SetRegisterLocation(r.Context(), id, locationID); err != nil {
			renderRegistersDialogError(w, r, "registers.error.update")
			return
		}
		// ut-docs#895 review: this endpoint always updates both name and
		// location together now, so "register_rename" would mislabel a
		// location-only edit in the audit trail.
		audit(r, actor.ID, id, "register_update")
		redirectRegisters(w, r, "/registers")
	})

	mux.HandleFunc("POST /api/registers/{id}/active", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := requireManager(w, r)
		if !ok {
			return
		}
		if !requirePrimary(w, r) {
			return
		}
		id := r.PathValue("id")
		_ = r.ParseForm()
		activate := r.PostFormValue("active") == "1"
		if activate {
			// ut-docs#7098: also clears the retired history, so the link table
			// never calls an active register retired.
			if err := posRepo.ReactivateRegister(r.Context(), id, actor.ID); err != nil {
				renderRegistersDialogError(w, r, "registers.error.update")
				return
			}
			audit(r, actor.ID, id, "register_activate")
			redirectRegisters(w, r, "/registers")
			return
		}
		// Retire: the one guarded path (ut-docs#7098). A register with shift/sale
		// history is still retired (history stays); the repo refuses the shop's
		// own register, the last active one, an open shift, unsent sales and,
		// here, a register whose till is still in use (ut-docs#3387).
		// The row's Retire button posts reason=manual and gets its errors on
		// the page (/registers?err=); the edit dialog's Deactivate keeps its
		// in-dialog message.
		fromRow := r.PostFormValue("reason") != ""
		fail := func(key string) {
			if fromRow {
				redirectRegisters(w, r, "/registers?err="+key)
				return
			}
			renderRegistersDialogError(w, r, key)
		}
		live, err := registerTillLive(r.Context(), d, id)
		if err != nil {
			fail("registers.error.update")
			return
		}
		if _, err := posRepo.RetireRegister(r.Context(), id, data.RetiredManual, "", data.RetireOpts{ActorID: actor.ID, NotInUse: live}); err != nil {
			switch {
			case errors.Is(err, data.ErrRetireSelf):
				fail("registers.error.retire_self")
			case errors.Is(err, data.ErrRetireLast):
				if fromRow {
					fail("registers.error.retire_last")
				} else {
					fail("registers.error.last_active")
				}
			case errors.Is(err, data.ErrRetireOpenShift):
				fail("registers.error.retire_open_shift")
			case errors.Is(err, data.ErrRetireInUse):
				fail("registers.error.retire_in_use")
			case errors.Is(err, data.ErrRetireUnsent):
				fail("registers.error.retire_unsent")
			default:
				fail("registers.error.update")
			}
			return
		}
		redirectRegisters(w, r, "/registers")
	})

	// ut-docs#7098: the auto-retire switch (default off). Manager, primary only.
	mux.HandleFunc("POST /registers/auto-retire", func(w http.ResponseWriter, r *http.Request) {
		actor, ok := requireManager(w, r)
		if !ok {
			return
		}
		if !requirePrimary(w, r) {
			return
		}
		_ = r.ParseForm()
		on := r.PostFormValue("enabled") == "1"
		v := "0"
		if on {
			v = "1"
		}
		if err := d.Settings.Set(r.Context(), settingAutoRetireEnabled, v); err != nil {
			renderRegistersDialogError(w, r, "registers.error.update")
			return
		}
		audit(r, actor.ID, "auto_retire", "register_auto_retire_"+map[bool]string{true: "on", false: "off"}[on])
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<span class="muted" role="status">%s</span>`, html.EscapeString(httpx.T(httpx.RequestLocale(r), "registers.auto_retire.saved")))
	})
}
