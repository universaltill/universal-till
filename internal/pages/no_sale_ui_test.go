package pages

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/print"
)

// Owner 2026-12-22: "the no sale plugin should do it". A plugin button whose
// target_action is the core action "core:no_sale" runs the till's own No
// Sale (gated by cash_adjustment, counted, audited) from the sale screen:
// POST /ui/pos/no-sale, an htmx form route with the manager-PIN prompt.

func postNoSaleUI(mux *http.ServeMux, u auth.User, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/ui/pos/no-sale", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req = auth.WithUser(req, u)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestNoSaleUI_ManagerOpensDrawerAndRecordsIt(t *testing.T) {
	mux, dp, dev := newNoSaleTestDeps(t, "device")
	rec := postNoSaleUI(mux, manager3134, url.Values{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(dev)
	if err != nil {
		t.Fatal(err)
	}
	if want := print.DrawerKickBytes(5); !bytes.Equal(got, want) {
		t.Fatalf("printer got % x, want only the kick % x", got, want)
	}
	if rows := noSaleRows(t, dp.Db); len(rows) != 1 || rows[0].actor != "mgr1" {
		t.Fatalf("want one no_sale_events row by mgr1, got %+v", rows)
	}
	if a := noSaleAudit(t, dp.Db); len(a) != 1 {
		t.Fatalf("want one no_sale audit row, got %+v", a)
	}
	if !strings.Contains(rec.Body.String(), `role="status"`) {
		t.Fatalf("want an inline status notice, got %q", rec.Body.String())
	}
}

func TestNoSaleUI_CashierGetsPINPromptAndNothingOpens(t *testing.T) {
	mux, dp, dev := newNoSaleTestDeps(t, "device")
	rec := postNoSaleUI(mux, cashier3134, url.Values{})
	body := rec.Body.String()
	if !strings.Contains(body, `name="override_pin"`) || !strings.Contains(body, `name="approval"`) {
		t.Fatalf("want the bound manager-PIN prompt, got %d %q", rec.Code, body)
	}
	if got, _ := os.ReadFile(dev); len(got) != 0 {
		t.Fatalf("the drawer must stay shut until a manager approves, printer got % x", got)
	}
	assertNothingRecorded(t, dp)
}

func TestNoSaleUI_NoDrawerPrinterSaysSoAndRecordsNothing(t *testing.T) {
	mux, dp, _ := newNoSaleTestDeps(t, "system")
	rec := postNoSaleUI(mux, manager3134, url.Values{})
	if !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Fatalf("want an inline error notice, got %d %q", rec.Code, rec.Body.String())
	}
	assertNothingRecorded(t, dp)
}

// The sale screen draws a core:no_sale plugin button as the core No Sale
// action, never as an event publish.
func TestPluginButtons_CoreNoSaleButtonPostsTheCoreAction(t *testing.T) {
	d, _ := pluginPageTestDeps(t)
	isolatePluginsDir(t)
	seedTestPlugin(t, d.Db, "com.test.nosale", "No Sale", "1.1.0")
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,label,target_action,is_active,sort_order) VALUES('pe-ns','com.test.nosale','button','no-sale','No Sale','core:no_sale',1,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Init(t.Context(), &config.Config{Env: "test"}, d.Db); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerPluginPages(mux, d)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/plugin-buttons", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `hx-post="/ui/pos/no-sale"`) {
		t.Fatalf("a core:no_sale button must post the core No Sale, got:\n%s", body)
	}
	if strings.Contains(body, "/api/plugins/entries/com.test.nosale/no-sale/action") {
		t.Fatalf("a core:no_sale button must not publish an event, got:\n%s", body)
	}
}

// The plugin's event route never fires for a core-action button: the button
// is the core No Sale, not an event.
func TestPluginButtons_CoreActionButtonHasNoEventRoute(t *testing.T) {
	d, _ := pluginPageTestDeps(t)
	isolatePluginsDir(t)
	seedTestPlugin(t, d.Db, "com.test.nosale", "No Sale", "1.1.0")
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,label,target_action,trigger_event,is_active,sort_order) VALUES('pe-ns','com.test.nosale','button','no-sale','No Sale','core:no_sale','button.nosale.pressed',1,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Init(t.Context(), &config.Config{Env: "test"}, d.Db); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerPluginPages(mux, d)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/entries/com.test.nosale/no-sale/action", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d %s", rec.Code, rec.Body.String())
	}
}
