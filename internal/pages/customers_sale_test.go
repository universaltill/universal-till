package pages

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8120 slice 2: the sale-screen picker.

func saleDo(mux *http.ServeMux, user auth.User, method, path string, form url.Values) (int, string) {
	rec := custDoAs(mux, user, method, path, form)
	return rec.Code, rec.Body.String()
}

func TestCustomerSearch_NameAndPhoneTailOnlyTwoCharsMinimum(t *testing.T) {
	mux, _ := customersRig(t)
	cashier := auth.User{ID: "c1", Role: "cashier"}
	code, body := saleDo(mux, cashier, http.MethodGet, "/api/customers/search?q=pat", nil)
	if code != 200 || !strings.Contains(body, "Pat Example") || !strings.Contains(body, "…123") {
		t.Fatalf("search = %d %s, want Pat Example with phone tail …123", code, body)
	}
	for _, leak := range []string{"pat@example.com", "1 High Street", "Prefers a #2 fade", "07700 900123"} {
		if strings.Contains(body, leak) {
			t.Errorf("the picker must not return %q", leak)
		}
	}
	if _, b := saleDo(mux, cashier, http.MethodGet, "/api/customers/search?q=p", nil); strings.Contains(b, "Pat Example") {
		t.Errorf("a 1-character query returned a customer: %s", b)
	}
	if _, b := saleDo(mux, cashier, http.MethodGet, "/api/customers/search", nil); strings.Contains(b, "Pat Example") || strings.Contains(b, "Lee Sample") {
		t.Errorf("an empty query listed customers: %s", b)
	}
}

func setSetting(t *testing.T, dp *common.Deps, k, v string) {
	t.Helper()
	if _, err := dp.Db.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, k, v); err != nil {
		t.Fatal(err)
	}
}

func TestCustomerQuickAdd_CashierNeedsTheSwitchServiceShopDefaultsOn(t *testing.T) {
	mux, dp := customersRig(t)
	cashier := auth.User{ID: "c1", Role: "cashier"}
	f := url.Values{"name": {"Walk In"}, "phone": {"07700 900777"}}
	if code, body := saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", f); code != http.StatusForbidden || !strings.Contains(body, "forbidden") {
		t.Fatalf("switch unset on a non-service shop = %d %s, want 403", code, body)
	}
	setSetting(t, dp, common.KeyShopType, "service")
	code, body := saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", f)
	var resp struct {
		Data struct{ ID, Name string }
	}
	_ = json.Unmarshal([]byte(body), &resp)
	if code != 200 || resp.Data.Name != "Walk In" || resp.Data.ID == "" {
		t.Fatalf("service shop default = %d %s, want a created Walk In", code, body)
	}
	var src string
	_ = dp.Db.QueryRow(`SELECT source FROM customers WHERE id = ?`, resp.Data.ID).Scan(&src)
	if src != "sale_screen" {
		t.Fatalf("source = %q, want sale_screen", src)
	}
	setSetting(t, dp, data.KeyCashierQuickAdd, "false")
	if code, _ = saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", url.Values{"name": {"Another"}}); code != http.StatusForbidden {
		t.Fatalf("explicit off in a service shop = %d, want 403", code)
	}
}

func TestCustomerQuickAdd_DuplicateInvalidReplicaAndRateLimit(t *testing.T) {
	mux, dp := customersRig(t)
	setSetting(t, dp, data.KeyCashierQuickAdd, "true")
	cashier := auth.User{ID: "c1", Role: "cashier"}
	if code, body := saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", url.Values{"name": {"X"}, "email": {"pat@example.com"}}); code != http.StatusConflict || !strings.Contains(body, "duplicate_customer") || !strings.Contains(body, "Pat Example") {
		t.Fatalf("duplicate = %d %s", code, body)
	}
	if code, body := saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", url.Values{"name": {" "}}); code != http.StatusBadRequest || !strings.Contains(body, "invalid_name") {
		t.Fatalf("empty name = %d %s", code, body)
	}
	// A cashier cannot sneak an address or consent in.
	_, body := saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", url.Values{"name": {"Sneaky"}, "address": {"9 Road"}, "marketing_consent": {"1"}})
	var resp struct{ Data struct{ ID string } }
	_ = json.Unmarshal([]byte(body), &resp)
	var addr string
	var consent int
	_ = dp.Db.QueryRow(`SELECT COALESCE(address,''), marketing_consent FROM customers WHERE id = ?`, resp.Data.ID).Scan(&addr, &consent)
	if addr != "" || consent != 0 {
		t.Fatalf("quick add stored address=%q consent=%d, want neither", addr, consent)
	}
	var l quickAddLimiter
	now := time.Now()
	for i := 0; i < quickAddPerHour; i++ {
		if !l.allow("u", now) {
			t.Fatalf("add %d refused too early", i+1)
		}
	}
	if l.allow("u", now) || !l.allow("u", now.Add(61*time.Minute)) {
		t.Fatal("the 31st add in an hour must be refused and allowed again an hour later")
	}
	setSetting(t, dp, "sync.primary_url", "http://main.local:8080")
	if code, body := saleDo(mux, cashier, http.MethodPost, "/api/customers/quick-add", url.Values{"name": {"Late"}}); code != http.StatusConflict || !strings.Contains(body, "replica_use_primary") {
		t.Fatalf("replica = %d %s", code, body)
	}
}

func TestBasketCustomer_AttachShowsNameDetachClears(t *testing.T) {
	mux, dp := customersRig(t)
	dp.Engine = pos.NewServiceWithResolver(pos.Config{}, nil)
	cashier := auth.User{ID: "c1", Role: "cashier"}
	code, body := saleDo(mux, cashier, http.MethodPost, "/api/basket/customer", url.Values{"customer_id": {"c-pat"}})
	if code != 200 || !strings.Contains(body, "Pat Example") || dp.Engine.CustomerID() != "c-pat" {
		t.Fatalf("attach = %d customer=%q, want the basket to carry Pat Example", code, dp.Engine.CustomerID())
	}
	if !strings.Contains(body, `hx-delete="/api/basket/customer"`) {
		t.Error("an attached customer must be detachable from the basket")
	}
	if _, body = saleDo(mux, cashier, http.MethodDelete, "/api/basket/customer", nil); strings.Contains(body, "Pat Example") || dp.Engine.CustomerID() != "" {
		t.Fatalf("detach left customer %q", dp.Engine.CustomerID())
	}
	if _, body = saleDo(mux, cashier, http.MethodPost, "/api/basket/customer", url.Values{"customer_id": {"nope"}}); dp.Engine.CustomerID() != "" || !strings.Contains(body, "no longer available") {
		t.Fatalf("an unknown customer must not attach (customer=%q)", dp.Engine.CustomerID())
	}
}

func TestCustomersQuickAddSetting_ManagerOnlySavesTheSwitch(t *testing.T) {
	mux, dp := customersRig(t)
	if code, _ := saleDo(mux, auth.User{ID: "c1", Role: "cashier"}, http.MethodPost, "/ui/customers/quick-add-setting", url.Values{"enabled": {"true"}}); code != http.StatusForbidden {
		t.Fatalf("cashier = %d, want 403", code)
	}
	if code, _ := saleDo(mux, custManager, http.MethodPost, "/ui/customers/quick-add-setting", url.Values{"enabled": {"true"}}); code != http.StatusSeeOther {
		t.Fatalf("manager = %d, want 303", code)
	}
	var v string
	_ = dp.Db.QueryRow(`SELECT value FROM settings WHERE key = ?`, data.KeyCashierQuickAdd).Scan(&v)
	if v != "true" {
		t.Fatalf("saved %q, want true", v)
	}
}
