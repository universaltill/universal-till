package pages

import (
	"errors"
	"github.com/universaltill/universal-till/internal/auth"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Customers page (ut-docs#7946, slice 1): a searchable list of the shop's
// customers, one customer's detail with their visits (sales from sales and
// sales_archive) and private staff notes. Read-mostly: the only write is
// the notes text (POST /ui/customers/{id}/notes).
//
// Gate: "data_management" on every route. That is the action that already
// guards customer PII with email (GET /api/data/customers); "settings" was
// deliberately given an email-free picker. A cashier is sale-only (403).
//
// Notes are part of the synced customers row (admin bundle, main till
// wins), so they are writable on the main or a standalone till only; an
// additional till shows them read-only. The note text never reaches a log
// line, the audit payload, a URL or an attribute.
//
// Add, edit and Remove customer (ut-docs#8120): the form routes below; Remove
// reuses the erase path (/api/data/customers/erase: PIN step-up, sales kept
// anonymous). Customer PII is never cached.

// customerRowView is one list row as the template needs it.
type customerRowView struct {
	data.CustomerListRow
	Href string
}

// customerVisitView is one visit as the template needs it.
type customerVisitView struct {
	data.CustomerVisit
	JournalHref string // only for a sale still on the live tables
	Notes       []data.CustomerVisitNote
}

// customerVisitNoteView is a note as the template needs it.
type customerVisitNoteView struct {
	data.CustomerVisitNote
}

func customersNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// customersAction gates every route (a package-level const, so the permission
// page guard can see the action).
const customersAction = "data_management"

func registerCustomers(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)
	registerCustomersSale(mux, d, repo)
	registerCustomerAddresses(mux, d, repo)
	query := func(r *http.Request) string {
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		if rs := []rune(q); len(rs) > 100 {
			q = string(rs[:100])
		}
		return q
	}
	offsetOf := func(r *http.Request) int {
		n, err := strconv.Atoi(r.URL.Query().Get("offset"))
		if err != nil || n < 0 {
			return 0
		}
		if n > 1_000_000 {
			n = 1_000_000
		}
		return n
	}

	// listData builds one page of the list; ok=false means an error page was written.
	listData := func(w http.ResponseWriter, r *http.Request, q string, offset int) (map[string]any, bool) {
		rows, err := repo.ListCustomersPage(r.Context(), data.CustomerListFilter{Query: q, Limit: data.CustomerPageSize + 1, Offset: offset})
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return nil, false
		}
		more := len(rows) > data.CustomerPageSize
		if more {
			rows = rows[:data.CustomerPageSize]
		}
		views := make([]customerRowView, 0, len(rows))
		for _, row := range rows {
			views = append(views, customerRowView{CustomerListRow: row, Href: "/customers/" + url.PathEscape(row.ID)})
		}
		out := map[string]any{"customers": views, "q": q, "filtered": q != "", "more": more, "canWrite": d.SyncPrimaryURL(r.Context()) == ""}
		if q == "" && offset == 0 && len(views) == 0 {
			out["none"] = true // no customers at all: hide the search box
		}
		if more {
			params := url.Values{}
			if q != "" {
				params.Set("q", q)
			}
			params.Set("offset", strconv.Itoa(offset+data.CustomerPageSize))
			out["moreHref"] = "/ui/customers/list?" + params.Encode()
		}
		return out, true
	}

	mux.HandleFunc("GET /customers", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		q := query(r)
		list, ok := listData(w, r, q, 0)
		if !ok {
			return
		}
		httpx.Render("ui/pages/customers.html", map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "nav.customers"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"SyncPrimary": d.SyncPrimaryURL(r.Context()),
			"q":           q,
			"list":        list,
			"quickAdd":    cashierQuickAddOn(d, r),
			"isManager":   true, // the page itself needs data_management
			"quickAddErr": quickAddErrKey(r.URL.Query().Get("qa")),
		})(w, r)
	})

	mux.HandleFunc("GET /ui/customers/list", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		q, offset := query(r), offsetOf(r)
		list, ok := listData(w, r, q, offset)
		if !ok {
			return
		}
		block := "customers_list"
		if offset > 0 {
			block = "customers_more"
		} else if r.Header.Get("HX-Request") == "true" {
			// The search stays in the page address (Back restores it), as the
			// Gift vouchers search does (ut-docs#4257). Replace, not push.
			href := "/customers"
			if q != "" {
				href += "?" + url.Values{"q": {q}}.Encode()
			}
			w.Header().Set("HX-Replace-Url", href)
		}
		httpx.RenderBlock("ui/pages/customers.html", block, map[string]any{"list": list})(w, r)
	})

	mux.HandleFunc("GET /customers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		id := r.PathValue("id")
		c, err := repo.GetCustomerDetail(r.Context(), id)
		if errors.Is(err, data.ErrCustomerNotFound) {
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
			return
		}
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		visits, more, err := repo.CustomerVisits(r.Context(), id, data.CustomerVisitsLimit)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		allNotes, err := repo.ListCustomerVisitNotes(r.Context(), id)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		notesBySale := map[string][]data.CustomerVisitNote{}
		var looseNotes []data.CustomerVisitNote // visits with no sale
		for _, n := range allNotes {
			if n.SaleID == "" {
				looseNotes = append(looseNotes, n)
			} else {
				notesBySale[n.SaleID] = append(notesBySale[n.SaleID], n)
			}
		}
		views := make([]customerVisitView, 0, len(visits))
		for _, v := range visits {
			vv := customerVisitView{CustomerVisit: v}
			vv.Notes = notesBySale[v.SaleID]
			if !v.Archived {
				vv.JournalHref = journalHref(v.ReceiptNo)
			}
			views = append(views, vv)
		}
		addrHist, err := repo.CustomerAddressHistory(r.Context(), id, "")
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		var lastNote *data.CustomerVisitNote
		if len(allNotes) > 0 {
			lastNote = &allNotes[0] // newest first
		}
		var lastVisit *customerVisitView
		if len(views) > 0 {
			lastVisit, views = &views[0], views[1:]
		}
		httpx.Render("ui/pages/customer_detail.html", map[string]any{
			"lastVisit":    lastVisit,
			"addrHistory":  addrHist,
			"lastNote":     lastNote,
			"title":        httpx.T(httpx.RequestLocale(r), "nav.customers"),
			"theme":        d.ResolvedTheme(r),
			"menuItems":    d.MenuSnapshot(),
			"SyncPrimary":  d.SyncPrimaryURL(r.Context()),
			"customer":     c,
			"canWrite":     d.SyncPrimaryURL(r.Context()) == "",
			"visits":       views,
			"moreVisits":   more,
			"looseNotes":   looseNotes,
			"maxVisitNote": data.MaxVisitNoteRunes,
			"vnErr":        vnErrKey(r.URL.Query().Get("vn")),
			"addrErr":      r.URL.Query().Get("ae") != "",
			"country":      shopCountryCode(d, r),
		})(w, r)
	})

	// ---- add / edit by hand (ut-docs#8120, slice 1) ----
	// Writes happen on the main or a standalone till only: the customers row is
	// part of the synced bundle and primary-wins, so a write on an additional
	// till would be reverted. Values never reach a log line or the audit payload.
	isReplica := func(r *http.Request) bool { return d.SyncPrimaryURL(r.Context()) != "" }
	formView := func(r *http.Request, c data.CustomerDetail, id, errKey, errField string, dups []data.DuplicateHit) map[string]any {
		return map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "nav.customers"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"SyncPrimary": d.SyncPrimaryURL(r.Context()),
			"c":           c,
			"id":          id,
			"idPath":      url.PathEscape(id),
			"isNew":       id == "",
			"errKey":      errKey,
			"errField":    errField,
			"dups":        dups,
			"openAddr":    strings.HasPrefix(errField, "addr_") || !c.Delivery.Address.IsZero(),
			"country":     shopCountryCode(d, r),
		}
	}
	renderForm := func(w http.ResponseWriter, r *http.Request, status int, v map[string]any) {
		customersNoStore(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		httpx.Render("ui/pages/customer_form.html", v)(w, r)
	}
	mux.HandleFunc("GET /customers/new", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		status, errKey := http.StatusOK, ""
		if isReplica(r) {
			status, errKey = http.StatusConflict, "customers.error.replica_add_use_primary"
		}
		renderForm(w, r, status, formView(r, data.CustomerDetail{}, "", errKey, "", nil))
	})
	mux.HandleFunc("GET /customers/{id}/edit", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		id := r.PathValue("id")
		c, err := repo.GetCustomerDetail(r.Context(), id)
		if errors.Is(err, data.ErrCustomerNotFound) {
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
			return
		}
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		status, errKey := http.StatusOK, ""
		if isReplica(r) {
			status, errKey = http.StatusConflict, "customers.error.replica_use_primary"
		}
		renderForm(w, r, status, formView(r, c, id, errKey, "", nil))
	})
	// Find address on the form: the same lookup as Shop details (cloud first,
	// OpenStreetMap as the fallback); only country + postcode leave the till.
	mux.HandleFunc("POST /ui/customers/address-lookup", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) || !canPerform(d, r, customersAction) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		serveAddressLookup(w, r, d)
	})
	// save handles both POST routes; id == "" is a new customer.
	save := func(w http.ResponseWriter, r *http.Request, id string) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		if err := r.ParseForm(); err != nil {
			httpx.RenderError(w, r, http.StatusBadRequest, "common.error.server", nil)
			return
		}
		in := data.CustomerInput{Name: r.PostFormValue("name"), Phone: r.PostFormValue("phone"), Email: r.PostFormValue("email"),
			MarketingConsent: r.PostFormValue("marketing_consent") == "1"}
		typed := data.CustomerDetail{ID: id, Name: in.Name, Phone: in.Phone, Email: in.Email,
			MarketingConsent: in.MarketingConsent, UpdatedAt: r.PostFormValue("updated_at")}
		if id == "" && r.PostFormValue("add_address") == "1" {
			ai := addressInputFromForm(r)
			in.Address = &ai
			typed.Delivery = data.CustomerAddressRow{Kind: ai.Kind, Address: ai.Addr, Phone: ai.Phone, Instructions: ai.Instructions, VATNumber: ai.VATNumber, Contact: ai.Contact}
		}
		if isReplica(r) {
			key := "customers.error.replica_add_use_primary"
			if id != "" {
				key = "customers.error.replica_use_primary"
			}
			renderForm(w, r, http.StatusConflict, formView(r, typed, id, key, "", nil))
			return
		}
		clean, err := in.Clean()
		var fe *data.CustomerFieldError
		var ae *data.AddressFieldError
		switch {
		case errors.As(err, &fe):
			renderForm(w, r, http.StatusBadRequest, formView(r, typed, id, "customers.form.error."+fe.Field, fe.Field, nil))
			return
		case errors.As(err, &ae):
			renderForm(w, r, http.StatusBadRequest, formView(r, typed, id, "customers.address.error."+ae.Field, "addr_"+ae.Field, nil))
			return
		}
		if r.PostFormValue("confirm_duplicate") != "1" {
			dups, derr := repo.FindCustomerDuplicates(r.Context(), clean, id)
			if derr != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", derr)
				return
			}
			if len(dups) > 0 {
				renderForm(w, r, http.StatusConflict, formView(r, typed, id, "customers.dup.title", "", dups))
				return
			}
		}
		actor := getSessionUserID(r)
		if id == "" {
			newID, cerr := repo.CreateCustomer(r.Context(), clean, actor, data.CustomerSourceManual)
			if cerr != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", cerr)
				return
			}
			id = newID
		} else {
			switch uerr := repo.UpdateCustomer(r.Context(), id, clean, r.PostFormValue("updated_at"), actor); {
			case errors.Is(uerr, data.ErrCustomerNotFound):
				httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
				return
			case errors.Is(uerr, data.ErrCustomerChanged):
				renderForm(w, r, http.StatusConflict, formView(r, typed, id, "customers.form.error.changed", "", nil))
				return
			case uerr != nil:
				httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", uerr)
				return
			}
		}
		http.Redirect(w, r, "/customers/"+url.PathEscape(id), http.StatusSeeOther)
	}
	mux.HandleFunc("POST /ui/customers", func(w http.ResponseWriter, r *http.Request) { save(w, r, "") })
	mux.HandleFunc("POST /ui/customers/{id}", func(w http.ResponseWriter, r *http.Request) { save(w, r, r.PathValue("id")) })

	// ---- a note per visit (slice 3) ----
	backToCustomer := func(w http.ResponseWriter, r *http.Request, id, vn string) {
		u := "/customers/" + url.PathEscape(id)
		if vn != "" {
			u += "?vn=" + vn
		}
		http.Redirect(w, r, u+"#visits", http.StatusSeeOther)
	}
	visitNoteGate := func(w http.ResponseWriter, r *http.Request) bool {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return false
		}
		if !requirePage(d, w, r, customersAction) {
			return false
		}
		customersNoStore(w)
		return true
	}
	mux.HandleFunc("POST /ui/customers/{id}/visit-notes", func(w http.ResponseWriter, r *http.Request) {
		if !visitNoteGate(w, r) {
			return
		}
		id := r.PathValue("id")
		if isReplica(r) {
			backToCustomer(w, r, id, "replica")
			return
		}
		if err := r.ParseForm(); err != nil {
			httpx.RenderError(w, r, http.StatusBadRequest, "common.error.server", nil)
			return
		}
		author := ""
		if u, ok := auth.FromContext(r.Context()); ok {
			author = u.DisplayName
		}
		_, err := repo.AddCustomerVisitNote(r.Context(), id, strings.TrimSpace(r.PostFormValue("sale_id")), r.PostFormValue("note"), author, getSessionUserID(r))
		switch {
		case errors.Is(err, data.ErrCustomerNotFound):
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
		case errors.Is(err, data.ErrVisitNoteInvalid), errors.Is(err, data.ErrVisitNoteSale):
			backToCustomer(w, r, id, "invalid")
		case errors.Is(err, data.ErrVisitNoteTooLong):
			backToCustomer(w, r, id, "long")
		case errors.Is(err, data.ErrVisitNoteTooMany):
			backToCustomer(w, r, id, "many")
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
		default:
			backToCustomer(w, r, id, "")
		}
	})
	mux.HandleFunc("POST /ui/customers/{id}/visit-notes/{noteID}", func(w http.ResponseWriter, r *http.Request) {
		if !visitNoteGate(w, r) {
			return
		}
		id := r.PathValue("id")
		if isReplica(r) {
			backToCustomer(w, r, id, "replica")
			return
		}
		if err := r.ParseForm(); err != nil {
			httpx.RenderError(w, r, http.StatusBadRequest, "common.error.server", nil)
			return
		}
		switch err := repo.EditCustomerVisitNote(r.Context(), id, r.PathValue("noteID"), r.PostFormValue("note"), getSessionUserID(r)); {
		case errors.Is(err, data.ErrVisitNoteNotFound):
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
		case errors.Is(err, data.ErrVisitNoteInvalid):
			backToCustomer(w, r, id, "invalid")
		case errors.Is(err, data.ErrVisitNoteTooLong):
			backToCustomer(w, r, id, "long")
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
		default:
			backToCustomer(w, r, id, "")
		}
	})
	mux.HandleFunc("POST /ui/customers/{id}/visit-notes/{noteID}/delete", func(w http.ResponseWriter, r *http.Request) {
		if !visitNoteGate(w, r) {
			return
		}
		id := r.PathValue("id")
		if isReplica(r) {
			backToCustomer(w, r, id, "replica")
			return
		}
		switch err := repo.DeleteCustomerVisitNote(r.Context(), id, r.PathValue("noteID"), getSessionUserID(r)); {
		case errors.Is(err, data.ErrVisitNoteNotFound):
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
		default:
			backToCustomer(w, r, id, "")
		}
	})
}

// vnErrKey maps the ?vn= flag of the redirect to a message key.
func vnErrKey(k string) string {
	switch k {
	case "invalid":
		return "customers.visitnote.error.invalid"
	case "long":
		return "customers.visitnote.error.long"
	case "many":
		return "customers.visitnote.error.many"
	case "replica":
		return "customers.error.replica_use_primary"
	}
	return ""
}

// quickAddErrKey lets only the two known message keys through from the query.
func quickAddErrKey(k string) string {
	switch k {
	case "customers.error.replica_use_primary", "customers.quickadd.saved_failed":
		return k
	}
	return ""
}

// shopCountryCode is the shop's country code for the address lookup ("" if unset).
func shopCountryCode(d *common.Deps, r *http.Request) string {
	v, _, _ := d.Settings.Get(r.Context(), common.KeyCountry)
	return strings.ToUpper(strings.TrimSpace(v))
}

// customerAddressFromForm reads one standard address block: <prefix>_company,
// _line1.._line4, _postcode, _city, _region, _country.
func customerAddressFromForm(r *http.Request, prefix string) data.CustomerAddress {
	v := func(k string) string { return r.PostFormValue(prefix + "_" + k) }
	return data.CustomerAddress{Company: v("company"), Line1: v("line1"), Line2: v("line2"), Line3: v("line3"), Line4: v("line4"),
		Postcode: v("postcode"), City: v("city"), Region: v("region"), Country: v("country")}
}

// addressInputFromForm reads the add/edit address form: kind, also_billing,
// the standard block (prefix "address") and the extras of that kind.
func addressInputFromForm(r *http.Request) data.AddressInput {
	return data.AddressInput{
		Kind: r.PostFormValue("kind"), Addr: customerAddressFromForm(r, "address"),
		Phone: r.PostFormValue("delivery_phone"), Instructions: r.PostFormValue("delivery_instructions"),
		VATNumber: r.PostFormValue("vat_number"), Contact: r.PostFormValue("billing_contact"),
		AlsoBilling: r.PostFormValue("also_billing") == "1",
	}
}
