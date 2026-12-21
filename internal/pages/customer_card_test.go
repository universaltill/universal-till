package pages

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
)

// Owner 2026-12-16: the customer card on the sale screen (latest note, Notes,
// History). Read: a manager for any customer, anyone else only for the
// customer attached to the basket. Add: the quick-add right. Edit/delete stay
// on the manager-only customer page.

const cardNote = "Allergic to nut oil\nsecond line"

func cardRig(t *testing.T) (*http.ServeMux, *pos.Service, func(k, v string)) {
	t.Helper()
	// customerRecents is package-level: a customer another test picked for the
	// same user id would open the card without a basket customer (shuffle seed 22).
	customerRecents = recentPicks{}
	t.Cleanup(func() { customerRecents = recentPicks{} })
	mux, dp := customersRig(t)
	eng := pos.NewServiceWithResolver(pos.Config{}, nil)
	dp.Engine = eng
	if _, err := data.NewPOSRepo(dp.Db).AddCustomerVisitNote(context.Background(), "c-pat", "", cardNote, "Sam", "m1"); err != nil {
		t.Fatal(err)
	}
	return mux, eng, func(k, v string) { setSetting(t, dp, k, v) }
}

var cardCashier = auth.User{ID: "c1", Role: "cashier", DisplayName: "Casey"}

func TestCustomerCard_ManagerSeesLatestNoteAndButtons(t *testing.T) {
	mux, _, _ := cardRig(t)
	rec := custDoAs(mux, custManager, http.MethodGet, "/ui/customer-card/c-pat", nil)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("card = %d %.300s", rec.Code, body)
	}
	for _, want := range []string{"Pat Example", "Allergic to nut oil", `hx-get="/ui/customer-card/c-pat/notes"`, `hx-get="/ui/customer-card/c-pat/history"`} {
		if !strings.Contains(body, want) {
			t.Errorf("card lacks %q: %.600s", want, body)
		}
	}
	if strings.Contains(body, "second line") {
		t.Error("the card shows only the first line of the latest note")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("card must be no-store (notes are personal data)")
	}
	// A customer with no notes says so.
	if b := custDoAs(mux, custManager, http.MethodGet, "/ui/customer-card/c-lee", nil).Body.String(); !strings.Contains(b, "No notes yet") {
		t.Errorf("empty state missing: %.300s", b)
	}
	if code := custDoAs(mux, custManager, http.MethodGet, "/ui/customer-card/nope", nil).Code; code != http.StatusNotFound {
		t.Errorf("unknown customer = %d, want 404", code)
	}
}

func TestCustomerCard_NonManagerOnlyTheBasketCustomer(t *testing.T) {
	mux, eng, _ := cardRig(t)
	for _, p := range []string{"/ui/customer-card/c-pat", "/ui/customer-card/c-pat/notes", "/ui/customer-card/c-pat/history"} {
		rec := custDoAs(mux, cardCashier, http.MethodGet, p, nil)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "nut oil") {
			t.Fatalf("cashier, no customer attached: %s = %d, want 403 without the note", p, rec.Code)
		}
	}
	eng.SetCustomer("c-pat", "Pat Example")
	for _, p := range []string{"/ui/customer-card/c-pat", "/ui/customer-card/c-pat/notes"} {
		rec := custDoAs(mux, cardCashier, http.MethodGet, p, nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Allergic to nut oil") {
			t.Fatalf("cashier, Pat attached: %s = %d %.300s", p, rec.Code, rec.Body.String())
		}
	}
	if code := custDoAs(mux, cardCashier, http.MethodGet, "/ui/customer-card/c-lee/notes", nil).Code; code != http.StatusForbidden {
		t.Fatalf("cashier reading another customer's notes = %d, want 403", code)
	}
}

func TestCustomerCard_NotesSheetListsNewestFirstWithAuthor(t *testing.T) {
	mux, _, _ := cardRig(t)
	if _, code := custAddNote(mux, custManager, "c-pat", "Newer note"); code != 200 {
		t.Fatalf("add = %d", code)
	}
	body := custDoAs(mux, custManager, http.MethodGet, "/ui/customer-card/c-pat/notes", nil).Body.String()
	iNew, iOld := strings.Index(body, "Newer note"), strings.Index(body, "Allergic to nut oil")
	if iNew < 0 || iOld < 0 || iNew > iOld {
		t.Fatalf("notes not newest first: %.800s", body)
	}
	if !strings.Contains(body, "second line") || !strings.Contains(body, "Sam") {
		t.Error("the sheet shows the full note and its author")
	}
	if !strings.Contains(body, `href="/customers/c-pat#visits"`) {
		t.Error("a manager gets the way to edit or delete on the customer page")
	}
}

func custAddNote(mux *http.ServeMux, u auth.User, id, note string) (string, int) {
	rec := custDoAs(mux, u, http.MethodPost, "/ui/customer-card/"+id+"/notes", url.Values{"note": {note}})
	return rec.Body.String(), rec.Code
}

func TestCustomerCard_AddNoteNeedsTheAddCustomerRight(t *testing.T) {
	mux, eng, set := cardRig(t)
	eng.SetCustomer("c-pat", "Pat Example")
	if _, code := custAddNote(mux, cardCashier, "c-pat", "From the till"); code != http.StatusForbidden {
		t.Fatalf("cashier without the quick-add switch = %d, want 403", code)
	}
	set(data.KeyCashierQuickAdd, "true")
	body, code := custAddNote(mux, cardCashier, "c-pat", "From the till")
	if code != 200 || !strings.Contains(body, "From the till") || !strings.Contains(body, "Casey") {
		t.Fatalf("cashier with the switch = %d %.400s", code, body)
	}
	// The card is told to refresh.
	rec := custDoAs(mux, cardCashier, http.MethodPost, "/ui/customer-card/c-pat/notes", url.Values{"note": {"Again"}})
	if !strings.Contains(rec.Header().Get("HX-Trigger"), "ut-customer-notes-changed") {
		t.Errorf("HX-Trigger = %q, want ut-customer-notes-changed", rec.Header().Get("HX-Trigger"))
	}
	// Not the attached customer: refused even with the switch.
	if _, code := custAddNote(mux, cardCashier, "c-lee", "Sneaky"); code != http.StatusForbidden {
		t.Fatalf("cashier adding to a customer not attached = %d, want 403", code)
	}
	// Empty and too long are refused with a message, nothing stored.
	if body, code := custAddNote(mux, custManager, "c-pat", "   "); code != http.StatusBadRequest || !strings.Contains(body, "role=\"alert\"") {
		t.Fatalf("empty note = %d %.300s", code, body)
	}
	if _, code := custAddNote(mux, custManager, "c-pat", strings.Repeat("x", data.MaxVisitNoteRunes+1)); code != http.StatusBadRequest {
		t.Fatalf("too long = %d, want 400", code)
	}
	// Cross-site post refused.
	req := custDo(mux, http.MethodPost, "/ui/customer-card/c-pat/notes", url.Values{"note": {"x"}}, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if req.Code != http.StatusForbidden {
		t.Fatalf("cross-site = %d, want 403", req.Code)
	}
	// An additional till reads but never writes.
	set("sync.primary_url", "http://main.local:8080")
	if _, code := custAddNote(mux, custManager, "c-pat", "Replica"); code != http.StatusConflict {
		t.Fatalf("replica = %d, want 409", code)
	}
	if b := custDoAs(mux, custManager, http.MethodGet, "/ui/customer-card/c-pat/notes", nil).Body.String(); strings.Contains(b, `name="note"`) {
		t.Error("an additional till must not offer the add box")
	}
}

func TestCustomerCard_HistoryShowsVisitsManagerGetsThePage(t *testing.T) {
	mux, eng, _ := cardRig(t)
	eng.SetCustomer("c-pat", "Pat Example")
	cb := custDoAs(mux, cardCashier, http.MethodGet, "/ui/customer-card/c-pat/history", nil).Body.String()
	for _, want := range []string{"D-LIVE", "Haircut", `href="/journal?customer=c-pat"`} {
		if !strings.Contains(cb, want) {
			t.Errorf("history lacks %q: %.600s", want, cb)
		}
	}
	if strings.Contains(cb, `href="/customers/c-pat`) {
		t.Error("a cashier gets no link to the manager-only customer page")
	}
	if mb := custDoAs(mux, custManager, http.MethodGet, "/ui/customer-card/c-pat/history", nil).Body.String(); !strings.Contains(mb, `href="/customers/c-pat#visits"`) {
		t.Error("a manager gets the customer page link")
	}
}

func TestBasket_AttachedCustomerRendersTheCard(t *testing.T) {
	mux, _, _ := cardRig(t)
	_, body := saleDo(mux, cardCashier, http.MethodPost, "/api/basket/customer", url.Values{"customer_id": {"c-pat"}})
	for _, want := range []string{`hx-get="/ui/customer-card/c-pat"`, `id="cust-card-c-pat"`, "hx-preserve", `hx-delete="/api/basket/customer"`} {
		if !strings.Contains(body, want) {
			t.Errorf("basket lacks %q", want)
		}
	}
	// The basket itself never carries the note (it is fetched by staff only).
	if strings.Contains(body, "nut oil") {
		t.Error("the basket fragment must not embed note text")
	}
}

func TestReceipt_NeverCarriesCustomerNotes(t *testing.T) {
	_, dp := customersRig(t)
	repo := data.NewPOSRepo(dp.Db)
	if _, err := repo.AddCustomerVisitNote(context.Background(), "c-pat", "", cardNote, "Sam", "m1"); err != nil {
		t.Fatal(err)
	}
	name, lines, err := repo.SaleCustomerReceiptLines(context.Background(), "s-live")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(name+strings.Join(lines, "\n"), "nut oil") {
		t.Fatalf("receipt customer block leaks a note: %q %q", name, lines)
	}
}
