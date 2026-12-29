package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	dbpkg "github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func TestOptionTaxCodeEditor(t *testing.T) {
	chdirToRepoRoot(t)
	t.Setenv("UT_AUTH", "off")
	d, err := dbpkg.Open(filepath.Join(t.TempDir(), "till.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	db := d.DB
	for _, q := range []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat drinks', 1900)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g1', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name) VALUES ('o1', 'g1', 'Oat')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, &common.Deps{Db: db, State: common.RuntimeState{Theme: "default", Currency: "EUR"}, Menu: []common.MenuItem{}})
	post := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/catalog/modifier-option", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Hx-Target", "modifiers-list")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	page := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/modifiers", nil))
		return rec.Body.String()
	}
	stored := func(name string) string {
		t.Helper()
		var v string
		if err := db.QueryRow(`SELECT COALESCE(tax_code_id, '') FROM item_modifier_options WHERE name = ?`, name).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	edit := func(extra ...string) url.Values {
		v := url.Values{"groupId": {"g1"}, "id": {"o1"}, "name": {"Oat"}, "isActive": {"1"}}
		for i := 0; i < len(extra); i += 2 {
			v.Set(extra[i], extra[i+1])
		}
		return v
	}

	// Switched off: no field, and the server does not take one either.
	if strings.Contains(page(), `name="taxCodeId"`) {
		t.Fatal("the field shows while the switch is off")
	}
	if rec := post(edit("taxCodeId", "tx-oat")); rec.Code == http.StatusOK || stored("Oat") != "" {
		t.Fatalf("switch off: %d, stored %q", rec.Code, stored("Oat"))
	}
	if err := data.NewSettingsRepo(db).Set(context.Background(), entitlement.KeyOptionTaxCodes, "true"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page(), `name="taxCodeId"`) {
		t.Fatal("the field is missing while the switch is on")
	}
	if rec := post(edit("taxCodeId", "tx-oat")); rec.Code != http.StatusOK || stored("Oat") != "tx-oat" ||
		!strings.Contains(rec.Body.String(), `<option value="tx-oat" selected>`) {
		t.Fatalf("set: %d, stored %q", rec.Code, stored("Oat"))
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'option_tax_codes_changed' AND entity_id = 'g1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit rows = %d %v", n, err)
	}
	// An older additional till posts the option without the field.
	if rec := post(edit()); rec.Code != http.StatusOK || stored("Oat") != "tx-oat" {
		t.Fatalf("edit without the field: %d, stored %q", rec.Code, stored("Oat"))
	}
	// An unknown code changes nothing, the name included.
	if rec := post(edit("taxCodeId", "nope", "name", "Renamed")); rec.Code == http.StatusOK || stored("Oat") != "tx-oat" {
		t.Fatalf("unknown code: %d", rec.Code)
	}
	if rec := post(url.Values{"groupId": {"g1"}, "name": {"Soy"}, "isActive": {"1"}, "taxCodeId": {"tx-oat"}}); rec.Code != http.StatusOK || stored("Soy") != "tx-oat" {
		t.Fatalf("new option: %d", rec.Code)
	}
	// Switched off again: a stored code stays visible and can be taken off.
	if err := data.NewSettingsRepo(db).Set(context.Background(), entitlement.KeyOptionTaxCodes, "false"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page(), `<option value="tx-oat" selected>`) {
		t.Fatal("a stored code must stay visible")
	}
	if rec := post(edit("taxCodeId", "")); rec.Code != http.StatusOK || stored("Oat") != "" {
		t.Fatalf("clear: %d, stored %q", rec.Code, stored("Oat"))
	}
}
