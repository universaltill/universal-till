package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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
// Add / edit (ut-docs#8120, slice 1): GET /customers/new and
// /customers/{id}/edit are full-page forms (no dialog) that post to
// POST /ui/customers and POST /ui/customers/{id}; success is a 303 to the
// customer's page. Same gate, same-origin check and additional-till lock as
// the notes. A save that may duplicate another customer re-renders with a
// warning first ("Save anyway" confirms). Values never reach a log line, the
// audit payload (field names only) or a URL.
//
// There is no erase here: erasure stays in Settings > Data management (the
// page links to it). Customer PII is never cached.

// customerRowView is one list row as the template needs it.
type customerRowView struct {
	data.CustomerListRow
	Href string
}

// customerVisitView is one visit as the template needs it.
type customerVisitView struct {
	data.CustomerVisit
	JournalHref string // only for a sale still on the live tables
}

// customerDupView is one possible duplicate: the link text is the name.
type customerDupView struct{ Name, Href string }

// customerFormView is the add/edit form's state. ErrorKeys maps a field name
// to its message key ("" is the form-level error).
type customerFormView struct {
	Mode, ID, IDPath, Action string
	Input                    data.CustomerInput
	ErrorKeys                map[string]string
	Dups                     []customerDupView
	Consent                  string // the stored consent time on edit ("" = none)
	Replica                  bool
}

func customersNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// customersAction gates every route (a package-level const, so the permission
// page guard can see the action).
const customersAction = "data_management"

func registerCustomers(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)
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
		out := map[string]any{"customers": views, "q": q, "filtered": q != "", "more": more,
			"canEdit": d.SyncPrimaryURL(r.Context()) == ""}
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

	// notesData is the notes block's data. errKey/saved drive the status line.
	notesData := func(r *http.Request, id, notes, errKey string, saved bool) map[string]any {
		return map[string]any{
			"id":        id,
			"idPath":    url.PathEscape(id),
			"notes":     notes,
			"replica":   d.SyncPrimaryURL(r.Context()) != "",
			"errKey":    errKey,
			"saved":     saved,
			"maxLength": data.MaxCustomerNotesRunes,
		}
	}

	// ---- Add / edit form (ut-docs#8120) ----

	formPage := func(w http.ResponseWriter, r *http.Request, status int, v customerFormView) {
		replica := d.SyncPrimaryURL(r.Context())
		v.Replica = replica != ""
		cancel, title := "/customers", "customers.form.title_new"
		if v.Mode == "edit" {
			cancel, title = "/customers/"+v.IDPath, "customers.form.title_edit"
		}
		view := map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "nav.customers"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"SyncPrimary": replica,
			"f":           v,
			"cancelHref":  cancel,
			"titleKey":    title,
			"maxName":     data.MaxCustomerNameRunes,
			"maxEmail":    data.MaxCustomerEmailRunes,
			"maxPhone":    data.MaxCustomerPhoneRunes,
			"maxAddress":  data.MaxCustomerAddressRunes,
			"maxPostcode": data.MaxCustomerPostcodeRunes,
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		httpx.Render("ui/pages/customer_form.html", view)(w, r)
	}

	mux.HandleFunc("GET /customers/new", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		formPage(w, r, http.StatusOK, customerFormView{Mode: "new", Action: "/ui/customers"})
	})

	mux.HandleFunc("GET /customers/{id}/edit", func(w http.ResponseWriter, r *http.Request) {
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
		formPage(w, r, http.StatusOK, customerFormView{
			Mode: "edit", ID: id, IDPath: url.PathEscape(id), Action: "/ui/customers/" + url.PathEscape(id),
			Input:   data.CustomerInput{Name: c.Name, Email: c.Email, Phone: c.Phone, Address: c.Address, Postcode: c.Postcode, MarketingConsent: c.MarketingConsentAt != ""},
			Consent: c.MarketingConsentAt,
		})
	})

	// save handles both POSTs; id == "" creates.
	save := func(w http.ResponseWriter, r *http.Request, id string) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		v := customerFormView{Mode: "new", Action: "/ui/customers"}
		if id != "" {
			v = customerFormView{Mode: "edit", ID: id, IDPath: url.PathEscape(id), Action: "/ui/customers/" + url.PathEscape(id)}
		}
		if d.SyncPrimaryURL(r.Context()) != "" {
			// Replica: the row is primary-wins, a local write would be reverted.
			v.ErrorKeys = map[string]string{"": "customers.form.error.replica"}
			formPage(w, r, http.StatusConflict, v)
			return
		}
		if err := r.ParseForm(); err != nil {
			httpx.RenderError(w, r, http.StatusBadRequest, "common.error.server", nil)
			return
		}
		in := data.CustomerInput{
			Name:             strings.TrimSpace(r.PostFormValue("name")),
			Email:            strings.TrimSpace(r.PostFormValue("email")),
			Phone:            strings.TrimSpace(r.PostFormValue("phone")),
			Address:          strings.TrimSpace(r.PostFormValue("address")),
			Postcode:         strings.TrimSpace(r.PostFormValue("postcode")),
			MarketingConsent: r.PostFormValue("marketing_consent") == "1",
		}
		errs := map[string]string{}
		// Invalid UTF-8 is never echoed back: blank the field and say so.
		for name, p := range map[string]*string{"name": &in.Name, "email": &in.Email, "phone": &in.Phone, "address": &in.Address, "postcode": &in.Postcode} {
			if !utf8.ValidString(*p) {
				*p = ""
				errs[name] = "customers.form.error.invalid_text"
			}
		}
		v.Input = in
		if id != "" {
			if c, err := repo.GetCustomerDetail(r.Context(), id); err == nil {
				v.Consent = c.MarketingConsentAt
			}
		}
		for _, n := range data.InvalidCustomerFields(data.CustomerFields{Name: in.Name, Email: in.Email, Phone: in.Phone, Address: in.Address, Postcode: in.Postcode}) {
			if errs[n] == "" {
				errs[n] = "customers.form.error." + n
			}
		}
		// A blanked invalid-UTF-8 name is also empty, which the rules flag as
		// the name error: keep the more specific message.
		if len(errs) > 0 {
			v.ErrorKeys = errs
			formPage(w, r, http.StatusBadRequest, v)
			return
		}
		if r.PostFormValue("confirm_duplicate") != "1" {
			dups, err := repo.FindCustomerDuplicates(r.Context(), in, id)
			if err != nil {
				httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
				return
			}
			if len(dups) > 0 {
				v.Dups = make([]customerDupView, 0, len(dups))
				for _, dp := range dups {
					v.Dups = append(v.Dups, customerDupView{Name: dp.Name, Href: "/customers/" + url.PathEscape(dp.ID)})
				}
				formPage(w, r, http.StatusOK, v)
				return
			}
		}
		now := time.Now().UTC()
		var err error
		if id == "" {
			id, err = repo.CreateCustomer(r.Context(), getSessionUserID(r), in, now)
		} else {
			_, err = repo.UpdateCustomer(r.Context(), getSessionUserID(r), id, in, now)
		}
		var fe *data.CustomerFieldsError
		switch {
		case errors.Is(err, data.ErrCustomerNotFound):
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
			return
		case errors.As(err, &fe):
			v.ErrorKeys = map[string]string{}
			for _, n := range fe.Fields {
				v.ErrorKeys[n] = "customers.form.error." + n
			}
			formPage(w, r, http.StatusBadRequest, v)
			return
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		http.Redirect(w, r, "/customers/"+url.PathEscape(id), http.StatusSeeOther)
	}
	mux.HandleFunc("POST /ui/customers", func(w http.ResponseWriter, r *http.Request) { save(w, r, "") })
	mux.HandleFunc("POST /ui/customers/{id}", func(w http.ResponseWriter, r *http.Request) { save(w, r, r.PathValue("id")) })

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
		views := make([]customerVisitView, 0, len(visits))
		for _, v := range visits {
			vv := customerVisitView{CustomerVisit: v}
			if !v.Archived {
				vv.JournalHref = journalHref(v.ReceiptNo)
			}
			views = append(views, vv)
		}
		httpx.Render("ui/pages/customer_detail.html", map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "nav.customers"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"SyncPrimary": d.SyncPrimaryURL(r.Context()),
			"customer":    c,
			"canEdit":     d.SyncPrimaryURL(r.Context()) == "",
			"visits":      views,
			"moreVisits":  more,
			"notes":       notesData(r, id, c.Notes, "", false),
		})(w, r)
	})

	mux.HandleFunc("POST /ui/customers/{id}/notes", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !requirePage(d, w, r, customersAction) {
			return
		}
		customersNoStore(w)
		id := r.PathValue("id")
		block := func(status int, notes, errKey string, saved bool) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			httpx.RenderBlock("ui/pages/customer_detail.html", "customer_notes", map[string]any{"notes": notesData(r, id, notes, errKey, saved)})(w, r)
		}
		if d.SyncPrimaryURL(r.Context()) != "" {
			// Replica: the row is primary-wins, a local write would be reverted.
			// Show the stored notes, not an empty block.
			stored := ""
			if c, err := repo.GetCustomerDetail(r.Context(), id); err == nil {
				stored = c.Notes
			} else if errors.Is(err, data.ErrCustomerNotFound) {
				httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
				return
			}
			block(http.StatusConflict, stored, "customers.error.replica_use_primary", false)
			return
		}
		if err := r.ParseForm(); err != nil {
			block(http.StatusBadRequest, "", "common.error.server", false)
			return
		}
		notes := r.PostFormValue("notes")
		switch err := repo.UpdateCustomerNotes(r.Context(), id, notes); {
		case errors.Is(err, data.ErrCustomerNotesTooLong):
			block(http.StatusBadRequest, notes, "customers.notes.error.max_length", false)
			return
		case errors.Is(err, data.ErrCustomerNotesInvalid):
			// Invalid UTF-8 cannot be echoed back into the page: keep the stored notes.
			stored := ""
			if c, gerr := repo.GetCustomerDetail(r.Context(), id); gerr == nil {
				stored = c.Notes
			}
			block(http.StatusBadRequest, stored, "customers.notes.error.invalid", false)
			return
		case errors.Is(err, data.ErrCustomerNotFound):
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
			return
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		// The audit row names the customer, never the text (payload nil).
		actx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		_ = repo.InsertAudit(actx, nil, getSessionUserID(r), "customer", id, "customer_notes_updated", nil, time.Now().UTC().Format(time.RFC3339), "")
		c, err := repo.GetCustomerDetail(r.Context(), id)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		block(http.StatusOK, c.Notes, "", true)
	})
}
