package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7469: the optional location address on the Locations page, gated
// by the core setting locations.address_enabled (exactly "true"; default off).

func addrTestRig(t *testing.T, flag string) (*http.ServeMux, *common.Deps, string) {
	t.Helper()
	mux, d := newLocationsTestMux(t)
	if flag != "" {
		if err := d.Settings.Set(t.Context(), "locations.address_enabled", flag); err != nil {
			t.Fatalf("set flag: %v", err)
		}
	}
	// audit_log.actor_id has a real FK to users(id).
	if _, err := d.Db.Exec(`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES('m1','m1','Manager','','manager')`); err != nil {
		t.Fatalf("seed manager: %v", err)
	}
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("seed location: %v", err)
	}
	return mux, d, id
}

func addrStored(t *testing.T, d *common.Deps, id string) string {
	t.Helper()
	var s, p, c string
	if err := d.Db.QueryRow(`SELECT COALESCE(address_street,''), COALESCE(address_postcode,''), COALESCE(address_city,'') FROM stock_locations WHERE id = ?`, id).Scan(&s, &p, &c); err != nil {
		t.Fatalf("read address: %v", err)
	}
	return s + "|" + p + "|" + c
}

func addrAuditCount(t *testing.T, d *common.Deps, id string) int {
	t.Helper()
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action = 'stock_location_address_update'`, id).Scan(&n); err != nil {
		t.Fatalf("audit count: %v", err)
	}
	return n
}

func getLocations(mux *http.ServeMux, u auth.User) string {
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/locations", nil), u)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Body.String()
}

var addrManager = auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}

func TestLocationsAddress_FlagOnEditPersistsAuditsOnce(t *testing.T) {
	mux, d, id := addrTestRig(t, "true")
	form := url.Values{"name": {"Renamed Room"}, "street": {"  High St 1 "}, "postcode": {"AB1 2CD"}, "city": {"Leeds"}}
	rec := postForm(mux, "/api/locations/"+id, form, &addrManager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/locations" {
		t.Fatalf("edit: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if got := addrStored(t, d, id); got != "High St 1|AB1 2CD|Leeds" {
		t.Fatalf("stored = %q", got)
	}
	if n := addrAuditCount(t, d, id); n != 1 {
		t.Fatalf("audit rows = %d, want 1", n)
	}
	// Identical second post: no second audit row.
	postForm(mux, "/api/locations/"+id, form, &addrManager)
	if n := addrAuditCount(t, d, id); n != 1 {
		t.Fatalf("audit rows after identical post = %d, want 1", n)
	}
}

func TestLocationsAddress_FlagOnPostWithoutKeysKeepsAddress(t *testing.T) {
	mux, d, id := addrTestRig(t, "true")
	postForm(mux, "/api/locations/"+id, url.Values{"name": {"Room A"}, "street": {"S"}, "postcode": {"P"}, "city": {"C"}}, &addrManager)
	postForm(mux, "/api/locations/"+id, url.Values{"name": {"Room B"}}, &addrManager) // an old cached page
	if got := addrStored(t, d, id); got != "S|P|C" {
		t.Fatalf("address must survive a post without the keys, got %q", got)
	}
}

func TestLocationsAddress_FlagOnCreateWithAddress(t *testing.T) {
	mux, d, _ := addrTestRig(t, "true")
	rec := postForm(mux, "/api/locations", url.Values{"name": {"Pop-up"}, "street": {"Quay 9"}, "postcode": {"E1"}, "city": {"London"}}, &addrManager)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", rec.Code)
	}
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations WHERE name = 'Pop-up'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if got := addrStored(t, d, id); got != "Quay 9|E1|London" {
		t.Fatalf("stored = %q", got)
	}
}

func TestLocationsAddress_FlagOffIgnoresAddressKeys(t *testing.T) {
	for _, flag := range []string{"", "false", "TRUE", "1", "True"} {
		mux, d, id := addrTestRig(t, flag)
		rec := postForm(mux, "/api/locations/"+id, url.Values{"name": {"Kept"}, "street": {"X"}, "postcode": {"Y"}, "city": {"Z"}}, &addrManager)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("flag %q: code %d", flag, rec.Code)
		}
		if got := addrStored(t, d, id); got != "||" {
			t.Fatalf("flag %q: address written while off: %q", flag, got)
		}
		postForm(mux, "/api/locations", url.Values{"name": {"New " + flag}, "street": {"X"}}, &addrManager)
		var n int
		_ = d.Db.QueryRow(`SELECT COUNT(*) FROM stock_locations WHERE address_street = 'X'`).Scan(&n)
		if n != 0 {
			t.Fatalf("flag %q: create wrote an address while off", flag)
		}
	}
}

func TestLocationsAddress_Refusals(t *testing.T) {
	mux, d, id := addrTestRig(t, "true")
	form := url.Values{"name": {"N"}, "street": {"S"}, "postcode": {"P"}, "city": {"C"}}
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	if rec := postForm(mux, "/api/locations/"+id, form, &cashier); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d, want 403", rec.Code)
	}
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	rec := postForm(mux, "/api/locations/"+id, form, &addrManager)
	if rec.Header().Get("Location") != "/locations?err=locations.error.replica_use_primary" {
		t.Fatalf("replica: loc=%q", rec.Header().Get("Location"))
	}
	if got := addrStored(t, d, id); got != "||" {
		t.Fatalf("replica wrote an address: %q", got)
	}
	if err := d.Settings.Set(t.Context(), "sync.primary_url", ""); err != nil {
		t.Fatal(err)
	}
	// Unknown id: the rename already fails, the dialog error is shown.
	rec = postForm(mux, "/api/locations/ghost", form, &addrManager)
	if !strings.HasPrefix(rec.Header().Get("Location"), "/locations?err=locations.error.") {
		t.Fatalf("unknown id: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestLocationsAddress_RenderFlagOnAndOff(t *testing.T) {
	mux, d, id := addrTestRig(t, "true")
	if _, err := d.Db.Exec(`UPDATE stock_locations SET address_street='Hauptstr. 1', address_postcode='10115', address_city='Berlin' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	body := getLocations(mux, addrManager)
	for _, want := range []string{`data-field-street="Hauptstr. 1"`, `data-field-postcode="10115"`, `data-field-city="Berlin"`, `name="street"`, `name="postcode"`, `name="city"`, `autocomplete="address-line1"`, `autocomplete="postal-code"`, `autocomplete="address-level2"`, "Hauptstr. 1, 10115 Berlin"} {
		if !strings.Contains(body, want) {
			t.Errorf("flag on: page missing %q", want)
		}
	}
	if strings.Contains(body, "null") && strings.Contains(body, ">null<") {
		t.Error("never render null")
	}
	// An all-empty address is an empty cell, never a lone comma.
	if _, err := d.Db.Exec(`UPDATE stock_locations SET address_street=NULL, address_postcode=NULL, address_city=NULL WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if body := getLocations(mux, addrManager); strings.Contains(body, "location-address\">,") || strings.Contains(body, ">null<") {
		t.Errorf("empty address rendered badly")
	}

	for _, flag := range []string{"", "false", "TRUE", "1"} {
		mux2, d2, id2 := addrTestRig(t, flag)
		if _, err := d2.Db.Exec(`UPDATE stock_locations SET address_street='Hauptstr. 1' WHERE id = ?`, id2); err != nil {
			t.Fatal(err)
		}
		off := getLocations(mux2, addrManager)
		for _, bad := range []string{"data-field-street", "name=\"street\"", "locations.address", "Hauptstr. 1", "Address"} {
			if strings.Contains(off, bad) {
				t.Errorf("flag %q: page must not contain %q", flag, bad)
			}
		}
	}
}

// The legacy German route keeps working and now audits the neutral action.
func TestLocationsAddress_LegacyFiscalRouteStillWorks(t *testing.T) {
	mux, d := newFiscalRegisterTestMux(t)
	var id string
	if err := d.Db.QueryRow(`SELECT id FROM stock_locations ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	rec := postForm(mux, "/api/fiscal-register/locations/"+id+"/address", url.Values{"street": {"Alt 1"}, "postcode": {"1"}, "city": {"Bonn"}}, &addrManager)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/fiscal-register" {
		t.Fatalf("legacy: code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	if got := addrStored(t, d, id); got != "Alt 1|1|Bonn" {
		t.Fatalf("stored = %q", got)
	}
	if n := addrAuditCount(t, d, id); n != 1 {
		t.Fatalf("neutral audit rows = %d, want 1", n)
	}
}
