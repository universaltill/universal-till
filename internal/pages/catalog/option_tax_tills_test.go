package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	dbpkg "github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// An additional till that does not know option tax codes would charge too
// little: no code is set while the shop has one.
func TestOptionTaxCode_RefusedWhileATillIsTooOld(t *testing.T) {
	chdirToRepoRoot(t)
	t.Setenv("UT_AUTH", "off")
	ctx := context.Background()
	d, err := dbpkg.Open(filepath.Join(t.TempDir(), "till.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, q := range []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx-oat', 'Oat drinks', 1900)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g1', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name) VALUES ('o1', 'g1', 'Oat')`,
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := data.NewSettingsRepo(d.DB).Set(ctx, entitlement.KeyOptionTaxCodes, "true"); err != nil {
		t.Fatal(err)
	}
	tills := data.NewTillsRepo(d.DB)
	till := func(name string, seen time.Duration) string {
		id, err := tills.InsertTill(ctx, name, "hash-"+name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(`UPDATE tills SET last_seen_at = ? WHERE id = ?`, time.Now().Add(-seen).UTC().Format(time.RFC3339), id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	terrace, cellar := till("Terrace", time.Minute), till("Cellar", 40*24*time.Hour)
	mux := http.NewServeMux()
	Register(mux, &common.Deps{Db: d.DB, State: common.RuntimeState{Theme: "default", Currency: "EUR"}, Menu: []common.MenuItem{}})
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Hx-Target", "modifiers-list")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	save := func(code string) *httptest.ResponseRecorder {
		return post("/api/catalog/modifier-option", url.Values{"groupId": {"g1"}, "id": {"o1"}, "name": {"Oat"}, "isActive": {"1"}, "taxCodeId": {code}})
	}
	stored := func() (v string) {
		if err := d.DB.QueryRow(`SELECT COALESCE(tax_code_id, '') FROM item_modifier_options WHERE id = 'o1'`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	refused := func(step string, names ...string) {
		t.Helper()
		rec := save("tx-oat")
		if rec.Code != http.StatusConflict || stored() != "" {
			t.Fatalf("%s: %d, stored %q", step, rec.Code, stored())
		}
		for _, n := range append(names, "0.47.0") {
			if !strings.Contains(rec.Body.String(), n) {
				t.Fatalf("%s: the answer does not name %s", step, n)
			}
		}
	}
	unused := func(id string) int {
		return post("/api/catalog/option-tax-unused-till", url.Values{"tillId": {id}}).Code
	}
	refused("two old tills", "Terrace", "Cellar")
	// Saving the option without a code still works.
	if rec := save(""); rec.Code != http.StatusOK {
		t.Fatalf("without a code: %d", rec.Code)
	}
	if c := unused(terrace); c != http.StatusConflict {
		t.Fatalf("a till in use was confirmed as unused: %d", c)
	}
	if c := unused(cellar); c != http.StatusOK {
		t.Fatalf("confirm: %d", c)
	}
	refused("one old till", "Terrace")
	if err := tills.RecordTillCapabilities(ctx, terrace, []string{data.OptionTaxCodeCap}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := save("tx-oat"); rec.Code != http.StatusOK || stored() != "tx-oat" {
		t.Fatalf("all tills ready: %d, stored %q", rec.Code, stored())
	}
	page := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/modifiers", nil))
		return rec.Body.String()
	}
	const warning = `data-testid="option-tax-old-tills"`
	if strings.Contains(page(), warning) {
		t.Fatal("a warning although every till is ready")
	}
	// An old till joins later: a lasting warning, also with the switch off, and a stored
	// code can be kept or taken off.
	till("Kiosk", time.Minute)
	if err := data.NewSettingsRepo(d.DB).Set(ctx, entitlement.KeyOptionTaxCodes, "false"); err != nil {
		t.Fatal(err)
	}
	if p := page(); !strings.Contains(p, warning) || !strings.Contains(p, "Kiosk") {
		t.Fatal("no warning for an old till that joined later")
	}
	if rec := save("tx-oat"); rec.Code != http.StatusOK {
		t.Fatalf("keep the code: %d", rec.Code)
	}
	if rec := save(""); rec.Code != http.StatusOK || stored() != "" {
		t.Fatalf("take it off: %d", rec.Code)
	}
}
