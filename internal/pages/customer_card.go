package pages

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Customer card (owner 2026-12-16): once a customer is picked, staff see the
// latest note and can open the full notes and the visit history without
// leaving the screen. A generic, core-drawn component: the sale basket uses it,
// and any core-drawn customer picker can (no screen-specific words here).
//
// Read (card, notes, history): a manager (data_management) for any customer;
// any other till user only for the customer attached to the current basket,
// which attaching already let them choose (#3079: a cashier cannot browse the
// customer base or its notes). Add a note: the same right as adding a customer
// at the till (manager, or the shop's cashier quick-add switch), on the main
// or a standalone till only. Edit and delete stay on the manager-only customer
// page. Note text never reaches a log line, the audit payload, a URL, a
// receipt or a customer display; every answer is no-store.

const customerCardHistoryLimit = 10

const customerCardTpl = "ui/partials/customer_card.html"

func registerCustomerCard(mux *http.ServeMux, d *common.Deps, repo *data.POSRepo) {
	isManager := func(r *http.Request) bool { return canPerform(d, r, customersAction) }
	replica := func(r *http.Request) bool { return d.SyncPrimaryURL(r.Context()) != "" }

	// access answers the read gate and writes the refusal; ok=false means done.
	access := func(w http.ResponseWriter, r *http.Request) (id string, manager, ok bool) {
		customersNoStore(w)
		id = r.PathValue("id")
		manager = isManager(r)
		// Owner 2026-12-16: or a customer this user picked or added in the
		// last day (a customer field on another screen), the same power as
		// attaching it to the basket.
		picked := id != "" && customerRecents.has(getSessionUserID(r), id, time.Now())
		if !manager && !picked && (d.Engine == nil || id == "" || d.Engine.CustomerID() != id) {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "customers.card.forbidden"), http.StatusForbidden)
			return "", false, false
		}
		return id, manager, true
	}
	canAdd := func(r *http.Request, manager bool) bool {
		return !replica(r) && (manager || cashierQuickAddOn(d, r))
	}

	renderNotes := func(w http.ResponseWriter, r *http.Request, id string, manager bool, status int, errKey string) {
		name, err := repo.CustomerName(r.Context(), id)
		if err != nil || name == "" {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "customers.error.not_found"), http.StatusNotFound)
			return
		}
		notes, err := repo.ListCustomerVisitNotes(r.Context(), id)
		if err != nil {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "common.error.server"), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		httpx.RenderBlock(customerCardTpl, "customer_card_notes", map[string]any{
			"ID": id, "IDPath": url.PathEscape(id), "Name": name, "Notes": notes,
			"CanAdd": canAdd(r, manager), "Replica": replica(r), "Manager": manager,
			"Max": data.MaxVisitNoteRunes, "ErrKey": errKey,
		})(w, r)
	}

	mux.HandleFunc("GET /ui/customer-card/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _, ok := access(w, r)
		if !ok {
			return
		}
		name, err := repo.CustomerName(r.Context(), id)
		if err != nil || name == "" {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "customers.error.not_found"), http.StatusNotFound)
			return
		}
		notes, err := repo.ListCustomerVisitNotes(r.Context(), id)
		if err != nil {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "common.error.server"), http.StatusInternalServerError)
			return
		}
		v := map[string]any{"ID": id, "IDPath": url.PathEscape(id), "Name": name, "Count": len(notes)}
		if len(notes) > 0 {
			n := notes[0] // newest first
			first, _, more := strings.Cut(n.Note, "\n")
			v["Latest"], v["LatestMore"], v["LatestAt"], v["LatestBy"] = first, more, n.CreatedAt, n.AuthorName
		}
		httpx.RenderBlock(customerCardTpl, "customer_card", v)(w, r)
	})

	mux.HandleFunc("GET /ui/customer-card/{id}/notes", func(w http.ResponseWriter, r *http.Request) {
		id, manager, ok := access(w, r)
		if !ok {
			return
		}
		renderNotes(w, r, id, manager, http.StatusOK, "")
	})

	mux.HandleFunc("POST /ui/customer-card/{id}/notes", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		id, manager, ok := access(w, r)
		if !ok {
			return
		}
		if replica(r) {
			renderNotes(w, r, id, manager, http.StatusConflict, "customers.error.replica_use_primary")
			return
		}
		if !canAdd(r, manager) {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "customers.card.add_forbidden"), http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			renderNotes(w, r, id, manager, http.StatusBadRequest, "customers.visitnote.error.invalid")
			return
		}
		author := ""
		if u, ok := auth.FromContext(r.Context()); ok {
			author = u.DisplayName
		}
		_, err := repo.AddCustomerVisitNote(r.Context(), id, "", r.PostFormValue("note"), author, getSessionUserID(r))
		switch {
		case errors.Is(err, data.ErrCustomerNotFound):
			http.Error(w, httpx.T(httpx.RequestLocale(r), "customers.error.not_found"), http.StatusNotFound)
		case errors.Is(err, data.ErrVisitNoteInvalid):
			renderNotes(w, r, id, manager, http.StatusBadRequest, "customers.visitnote.error.invalid")
		case errors.Is(err, data.ErrVisitNoteTooLong):
			renderNotes(w, r, id, manager, http.StatusBadRequest, "customers.visitnote.error.long")
		case errors.Is(err, data.ErrVisitNoteTooMany):
			renderNotes(w, r, id, manager, http.StatusBadRequest, "customers.visitnote.error.many")
		case err != nil:
			http.Error(w, httpx.T(httpx.RequestLocale(r), "common.error.server"), http.StatusInternalServerError)
		default:
			// The card on the screen refreshes its latest note.
			w.Header().Set("HX-Trigger", "ut-customer-notes-changed")
			renderNotes(w, r, id, manager, http.StatusOK, "")
		}
	})

	mux.HandleFunc("GET /ui/customer-card/{id}/history", func(w http.ResponseWriter, r *http.Request) {
		id, manager, ok := access(w, r)
		if !ok {
			return
		}
		name, err := repo.CustomerName(r.Context(), id)
		if err != nil || name == "" {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "customers.error.not_found"), http.StatusNotFound)
			return
		}
		visits, more, err := repo.CustomerVisits(r.Context(), id, customerCardHistoryLimit)
		if err != nil {
			http.Error(w, httpx.T(httpx.RequestLocale(r), "common.error.server"), http.StatusInternalServerError)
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
		httpx.RenderBlock(customerCardTpl, "customer_card_history", map[string]any{
			"ID": id, "IDPath": url.PathEscape(id), "Name": name, "Visits": views, "More": more, "Manager": manager,
		})(w, r)
	})
}
