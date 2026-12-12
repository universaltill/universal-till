package pages

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A customer's addresses (owner 2026-12-12): the Addresses tab lists the
// current Delivery and Billing address; adding one of a kind moves the old
// current one to history, editing fixes the row in place, deleting moves it to
// history. Same gate and replica rule as the other customer writes; audit rows
// name fields, never values.
func registerCustomerAddresses(mux *http.ServeMux, d *common.Deps, repo *data.POSRepo) {
	isReplica := func(r *http.Request) bool { return d.SyncPrimaryURL(r.Context()) != "" }
	form := func(w http.ResponseWriter, r *http.Request, status int, id string, row data.CustomerAddressRow, isEdit bool, errKey, errField string) {
		c, err := repo.GetCustomerDetail(r.Context(), id)
		if errors.Is(err, data.ErrCustomerNotFound) {
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
			return
		}
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		customersNoStore(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		httpx.Render("ui/pages/customer_address_form.html", map[string]any{
			"title": httpx.T(httpx.RequestLocale(r), "nav.customers"), "theme": d.ResolvedTheme(r), "menuItems": d.MenuSnapshot(),
			"SyncPrimary": d.SyncPrimaryURL(r.Context()), "customer": c, "idPath": url.PathEscape(id), "row": row, "isEdit": isEdit,
			"errKey": errKey, "errField": errField, "country": shopCountryCode(d, r),
		})(w, r)
	}
	kindOf := func(r *http.Request) string {
		if r.URL.Query().Get("kind") == data.AddressKindBilling {
			return data.AddressKindBilling
		}
		return data.AddressKindAddress
	}
	mux.HandleFunc("GET /customers/{id}/addresses/new", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, customersAction) {
			return
		}
		status, errKey := http.StatusOK, ""
		if isReplica(r) {
			status, errKey = http.StatusConflict, "customers.error.replica_use_primary"
		}
		form(w, r, status, r.PathValue("id"), data.CustomerAddressRow{Kind: kindOf(r)}, false, errKey, "")
	})
	mux.HandleFunc("GET /customers/{id}/addresses/{aid}/edit", func(w http.ResponseWriter, r *http.Request) {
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
		row := c.Delivery
		if c.Billing.ID == r.PathValue("aid") {
			row = c.Billing
		}
		if row.ID == "" || row.ID != r.PathValue("aid") {
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
			return
		}
		status, errKey := http.StatusOK, ""
		if isReplica(r) {
			status, errKey = http.StatusConflict, "customers.error.replica_use_primary"
		}
		form(w, r, status, id, row, true, errKey, "")
	})
	gate := func(w http.ResponseWriter, r *http.Request) bool {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return false
		}
		if !requirePage(d, w, r, customersAction) {
			return false
		}
		customersNoStore(w)
		if err := r.ParseForm(); err != nil {
			httpx.RenderError(w, r, http.StatusBadRequest, "common.error.server", nil)
			return false
		}
		return true
	}
	back := func(w http.ResponseWriter, r *http.Request, id, flag string) {
		u := "/customers/" + url.PathEscape(id)
		if flag != "" {
			u += "?ae=" + flag
		}
		http.Redirect(w, r, u, http.StatusSeeOther)
	}
	// finish maps a repo error to a page (re-render the form on a bad field).
	finish := func(w http.ResponseWriter, r *http.Request, id string, row data.CustomerAddressRow, isEdit bool, err error) {
		var fe *data.AddressFieldError
		switch {
		case errors.As(err, &fe):
			form(w, r, http.StatusBadRequest, id, row, isEdit, "customers.address.error."+fe.Field, fe.Field)
		case errors.Is(err, data.ErrCustomerNotFound), errors.Is(err, data.ErrAddressNotFound):
			httpx.RenderError(w, r, http.StatusNotFound, "customers.error.not_found", nil)
		case errors.Is(err, data.ErrAddressTooMany):
			form(w, r, http.StatusBadRequest, id, row, isEdit, "customers.address.error.many", "")
		case err != nil:
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
		default:
			back(w, r, id, "")
		}
	}
	rowOf := func(in data.AddressInput, aid string) data.CustomerAddressRow {
		return data.CustomerAddressRow{ID: aid, Kind: in.Kind, Address: in.Addr, Phone: in.Phone, Instructions: in.Instructions, VATNumber: in.VATNumber, Contact: in.Contact}
	}
	mux.HandleFunc("POST /ui/customers/{id}/addresses", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		id := r.PathValue("id")
		if isReplica(r) {
			back(w, r, id, "replica")
			return
		}
		in := addressInputFromForm(r)
		_, err := repo.AddCustomerAddress(r.Context(), id, in, getSessionUserID(r))
		finish(w, r, id, rowOf(in, ""), false, err)
	})
	mux.HandleFunc("POST /ui/customers/{id}/addresses/{aid}", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		id := r.PathValue("id")
		if isReplica(r) {
			back(w, r, id, "replica")
			return
		}
		in := addressInputFromForm(r)
		finish(w, r, id, rowOf(in, r.PathValue("aid")), true, repo.EditCustomerAddress(r.Context(), id, r.PathValue("aid"), in, getSessionUserID(r)))
	})
	mux.HandleFunc("POST /ui/customers/{id}/addresses/{aid}/delete", func(w http.ResponseWriter, r *http.Request) {
		if !gate(w, r) {
			return
		}
		id := r.PathValue("id")
		if isReplica(r) {
			back(w, r, id, "replica")
			return
		}
		finish(w, r, id, data.CustomerAddressRow{}, false, repo.DeleteCustomerAddress(r.Context(), id, r.PathValue("aid"), getSessionUserID(r)))
	})
}
