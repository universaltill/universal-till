package pages

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// The customer field in plugin forms and the overlay's customer on the sale
// (owner 2026-12-16, design S1/S4). The plugin gets only a verified id; a new
// customer is matched or created on save by data.ResolveCustomer under the
// sale screen's gates.

const custFieldDoc = `{"document":{"version":1,"components":[
	{"type":"form","action":"book","submit":{"literal":"Save"},"fields":[
	 {"name":"customer","label":{"literal":"Customer"},"kind":"customer","query":"Ravi"}]}]}}`

var (
	cfManager = auth.User{ID: "m1", Role: "manager", DisplayName: "Max"}
	cfCashier = auth.User{ID: "c1", Role: "cashier", DisplayName: "Casey"}
)

func custFieldHarness(t *testing.T, grant bool) *viewHarness {
	t.Helper()
	t.Setenv("UT_AUTH", "on")
	customerAdds = quickAddLimiter{}
	customerRecents = recentPicks{}
	h := newViewHarness(t)
	if h.d.AuthSvc == nil {
		h.d.AuthSvc = auth.NewService(h.d.Db)
	}
	if h.d.Settings == nil {
		h.d.Settings = settings.NewStore(h.d.Db)
	}
	for _, u := range []auth.User{cfManager, cfCashier} {
		if _, err := h.d.Db.Exec(`INSERT OR IGNORE INTO users (id, username, display_name, role, is_active) VALUES (?, ?, ?, ?, 1)`, u.ID, u.ID, u.DisplayName, u.Role); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	if grant {
		if _, err := h.d.Db.Exec(`INSERT INTO plugin_permissions(id,plugin_id,permission,granted) VALUES('cp',?,?,1)`, viewPluginID, plugins.CustomersPickPermission); err != nil {
			t.Fatal(err)
		}
	}
	h.answerWith(custFieldDoc)
	return h
}

func (h *viewHarness) seedCustomer(name, phone string) string {
	h.t.Helper()
	id, err := data.NewPOSRepo(h.d.Db).CreateCustomer(context.Background(), data.CustomerInput{Name: name, Phone: phone}, "system", data.CustomerSourceManual)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func (h *viewHarness) postForm(u auth.User, vals url.Values) (*int, map[string]any) {
	h.t.Helper()
	vals.Set("_action", "book")
	vals.Set("_kind.customer", "customer")
	h.mu.Lock()
	h.lastPay = nil
	h.mu.Unlock()
	rec := h.doAs(http.MethodPost, "/plugin/views", vals, &u, map[string]string{"HX-Request": "true"})
	h.mu.Lock()
	defer h.mu.Unlock()
	code := rec.Code
	if h.lastPay == nil {
		return &code, nil
	}
	form, _ := h.lastPay["form"].(map[string]any)
	return &code, form
}

func customerCount(t *testing.T, h *viewHarness) int {
	t.Helper()
	var n int
	if err := h.d.Db.QueryRow(`SELECT COUNT(*) FROM customers`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCustomerField_DrawnForPickHolderWithNameAndTail(t *testing.T) {
	h := custFieldHarness(t, true)
	ravi := h.seedCustomer("Ravi Kumar", "07700 900123")
	h.answerWith(strings.Replace(custFieldDoc, `"query":"Ravi"`, `"value":"`+ravi+`"`, 1))
	rec := h.doAs(http.MethodGet, "/plugin/views", nil, &cfManager, nil)
	body := rec.Body.String()
	for _, want := range []string{`data-cust-field`, `name="_kind.customer" value="customer"`, `value="` + ravi + `"`, "Ravi Kumar", "…123", `name="_cnew.customer.consent"`} {
		if !strings.Contains(body, want) {
			t.Errorf("manager's field lacks %q", want)
		}
	}
	if strings.Contains(body, "900123") {
		t.Error("the full phone number must never be drawn")
	}
	// A cashier (switch off by default in a non-service shop): no New
	// customer, never the offers tick.
	setSetting(t, h.d, data.KeyCashierQuickAdd, "false")
	body = h.doAs(http.MethodGet, "/plugin/views", nil, &cfCashier, nil).Body.String()
	if strings.Contains(body, "_cnew.customer") || strings.Contains(body, "data-cust-add") {
		t.Error("a cashier without the switch must get no New customer part")
	}
	setSetting(t, h.d, data.KeyCashierQuickAdd, "true")
	body = h.doAs(http.MethodGet, "/plugin/views", nil, &cfCashier, nil).Body.String()
	if !strings.Contains(body, "_cnew.customer.name") || strings.Contains(body, "_cnew.customer.consent") {
		t.Error("a cashier with the switch gets New customer without the offers tick")
	}
}

func TestCustomerField_RefusedWithoutCustomersPick(t *testing.T) {
	h := custFieldHarness(t, false)
	body := h.doAs(http.MethodGet, "/plugin/views", nil, &cfManager, nil).Body.String()
	if strings.Contains(body, "data-cust-field") || !strings.Contains(body, "plugin-view-notice") {
		t.Fatalf("a plugin without customers:pick must not get a customer field drawn:\n%.400s", body)
	}
	ravi := h.seedCustomer("Ravi Kumar", "07700 900123")
	code, form := h.postForm(cfManager, url.Values{"customer": {ravi}})
	if form != nil || *code == http.StatusOK {
		t.Fatalf("post without the grant reached the plugin (%d, %v)", *code, form)
	}
}

func TestCustomerField_PickedIDVerifiedForgedRefused(t *testing.T) {
	h := custFieldHarness(t, true)
	ravi := h.seedCustomer("Ravi Kumar", "07700 900123")
	code, form := h.postForm(cfCashier, url.Values{"customer": {ravi}})
	if *code != http.StatusOK || form["customer"] != ravi {
		t.Fatalf("picked id: %d %v, want the id forwarded", *code, form)
	}
	if !customerRecents.has("c1", ravi, time.Now()) {
		t.Error("a pick is remembered for the user's Recent list")
	}
	code, form = h.postForm(cfCashier, url.Values{"customer": {"0b6c2d1e-aaaa-4bbb-8ccc-123456789abc"}})
	if form != nil || *code != http.StatusBadRequest {
		t.Fatalf("a forged (unknown) id: %d %v, want refused before the plugin", *code, form)
	}
	code, form = h.postForm(cfCashier, url.Values{"customer": {"x' OR '1'='1"}})
	if form != nil && form["customer"] != nil {
		t.Fatalf("a malformed id reached the plugin: %v", form)
	}
	_ = code
}

func TestCustomerField_NewCustomerCreatedOnSaveConsentManagerOnly(t *testing.T) {
	h := custFieldHarness(t, true)
	setSetting(t, h.d, data.KeyCashierQuickAdd, "true")
	before := customerCount(t, h)
	code, form := h.postForm(cfCashier, url.Values{"customer": {""}, "_cnew.customer.name": {"Ravi"}, "_cnew.customer.phone": {"07700 900777"}, "_cnew.customer.consent": {"true"}})
	if *code != http.StatusOK || form == nil {
		t.Fatalf("new customer: %d", *code)
	}
	id, _ := form["customer"].(string)
	if id == "" || customerCount(t, h) != before+1 {
		t.Fatalf("new customer: id %q, count %d (was %d)", id, customerCount(t, h), before)
	}
	var src string
	var consent int
	_ = h.d.Db.QueryRow(`SELECT source, marketing_consent FROM customers WHERE id = ?`, id).Scan(&src, &consent)
	if src != data.CustomerSourceDesk || consent != 0 {
		t.Fatalf("source %q consent %d: a cashier's offers tick is never stored", src, consent)
	}
	// Same phone again: linked to the existing customer, nothing created.
	code, form = h.postForm(cfManager, url.Values{"customer": {""}, "_cnew.customer.name": {"Ravi K"}, "_cnew.customer.phone": {"07700 900777"}})
	if *code != http.StatusOK || form["customer"] != id || customerCount(t, h) != before+1 {
		t.Fatalf("same phone: %d %v count %d, want linked to %s", *code, form, customerCount(t, h), id)
	}
}

func TestCustomerField_NewCustomerGates(t *testing.T) {
	h := custFieldHarness(t, true)
	setSetting(t, h.d, data.KeyCashierQuickAdd, "false")
	code, form := h.postForm(cfCashier, url.Values{"customer": {""}, "_cnew.customer.name": {"Tom"}})
	if form != nil || *code != http.StatusBadRequest || customerCount(t, h) != 0 {
		t.Fatalf("cashier with the switch off: %d %v, want refused, nothing created", *code, form)
	}
	setSetting(t, h.d, data.KeyCashierQuickAdd, "true")
	for i := 0; i < quickAddPerHour; i++ {
		if !customerAdds.allow("c1", time.Now()) {
			t.Fatal("limiter refused early")
		}
	}
	code, form = h.postForm(cfCashier, url.Values{"customer": {""}, "_cnew.customer.name": {"Tom"}})
	if form != nil || *code != http.StatusBadRequest {
		t.Fatalf("31st add in an hour: %d %v, want refused", *code, form)
	}
	if code, form = h.postForm(cfManager, url.Values{"customer": {""}, "_cnew.customer.name": {"Tom"}}); form == nil {
		t.Fatalf("a manager is not rate limited: %d", *code)
	}
	// Two customers share the phone/email: needs review, nothing created.
	a := h.seedCustomer("Al One", "07700 900888")
	if _, err := data.NewPOSRepo(h.d.Db).CreateCustomer(context.Background(), data.CustomerInput{Name: "Al Two", Email: "al@example.com"}, "m1", data.CustomerSourceManual); err != nil {
		t.Fatal(err)
	}
	n := customerCount(t, h)
	code, form = h.postForm(cfManager, url.Values{"customer": {""}, "_cnew.customer.name": {"Al"}, "_cnew.customer.phone": {"07700 900888"}, "_cnew.customer.email": {"al@example.com"}})
	if form != nil || customerCount(t, h) != n {
		t.Fatalf("ambiguous match: %d %v, want refused (needs review), nothing created; first match %s", *code, form, a)
	}
}

// ---- overlay: the visit's customer goes on the sale ----

func custOverlayDoc(customer string) string {
	return `{"document":{"version":1,"components":[
	{"type":"suggestions","items":[
	 {"label":{"literal":"Beard trim"},"effect":{"add_to_basket":{"sku":"SVC-1","qty":1,"ref":"appt:1:0","customer":"` + customer + `"}}},
	 {"label":{"literal":"Ravi"},"effect":{"set_customer":{"customer":"` + customer + `"}}}]}]}}`
}

var custValsRe = regexp.MustCompile(`hx-post="([^"]+)" hx-vals='([^']*)'`)

func overlayButtons(body string) map[string]url.Values {
	out := map[string]url.Values{}
	for _, m := range custValsRe.FindAllStringSubmatch(body, -1) {
		raw := html.UnescapeString(m[2])
		f := url.Values{}
		for _, k := range []string{"plugin", "sku", "ref", "sig", "customer"} {
			if mm := regexp.MustCompile(`"` + k + `":"([^"]*)"`).FindStringSubmatch(raw); mm != nil {
				f.Set(k, mm[1])
			}
		}
		if mm := regexp.MustCompile(`"qty":(\d+)`).FindStringSubmatch(raw); mm != nil {
			f.Set("qty", mm[1])
		}
		out[m[1]] = f
	}
	return out
}

func custOverlayHarness(t *testing.T) (*viewHarness, string) {
	t.Helper()
	h := newOverlayBasketHarness(t, true)
	if _, err := h.d.Db.Exec(`INSERT INTO plugin_permissions(id,plugin_id,permission,granted) VALUES('cp',?,?,1)`, viewPluginID, plugins.CustomersPickPermission); err != nil {
		t.Fatal(err)
	}
	registerCustomersSale(h.mux, h.d, data.NewPOSRepo(h.d.Db))
	ravi := h.seedCustomer("Ravi Kumar", "07700 900123")
	h.answerWith(custOverlayDoc(ravi))
	return h, ravi
}

func TestOverlayCustomer_AddToBasketAttachesOnceAndNeverReplaces(t *testing.T) {
	h, ravi := custOverlayHarness(t)
	body := h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlayHdr).Body.String()
	btn := overlayButtons(body)
	pick, ok := btn[pluginViewPickRoute]
	if !ok || pick.Get("customer") != ravi {
		t.Fatalf("pick button lacks the customer:\n%s", body)
	}
	if r := h.doAs(http.MethodPost, pluginViewPickRoute, pick, nil, map[string]string{"HX-Request": "true"}); r.Code != http.StatusOK {
		t.Fatalf("pick = %d", r.Code)
	}
	if h.d.Engine.CustomerID() != ravi {
		t.Fatalf("sale customer = %q, want the visit's customer", h.d.Engine.CustomerID())
	}
	// Idempotent: the same pick again changes nothing; and it never replaces
	// a customer the operator chose.
	h.d.Engine.SetCustomer("c-other", "Other")
	h.d.Engine.RemoveLine(h.d.Engine.Basket().Lines[0].LineKey)
	if r := h.doAs(http.MethodPost, pluginViewPickRoute, pick, nil, map[string]string{"HX-Request": "true"}); r.Code != http.StatusOK {
		t.Fatalf("pick again = %d", r.Code)
	}
	if h.d.Engine.CustomerID() != "c-other" {
		t.Fatal("a line's customer must never replace the customer already on the sale")
	}
	// A forged customer under the same signature is refused.
	forged := url.Values{}
	for k, v := range pick {
		forged[k] = v
	}
	forged.Set("customer", "0b6c2d1e-aaaa-4bbb-8ccc-123456789abc")
	if r := h.doAs(http.MethodPost, pluginViewPickRoute, forged, nil, map[string]string{"HX-Request": "true"}); r.Code != http.StatusForbidden {
		t.Fatalf("forged customer = %d, want 403", r.Code)
	}
}

func TestOverlayCustomer_SetCustomerButtonAndOnSaleState(t *testing.T) {
	h, ravi := custOverlayHarness(t)
	body := h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlayHdr).Body.String()
	set, ok := overlayButtons(body)["/api/pos/plugin-view/customer"]
	if !ok {
		t.Fatalf("no set_customer button:\n%s", body)
	}
	if r := h.doAs(http.MethodPost, "/api/pos/plugin-view/customer", set, nil, map[string]string{"HX-Request": "true"}); r.Code != http.StatusOK {
		t.Fatalf("set customer = %d %s", r.Code, r.Body.String())
	}
	if h.d.Engine.CustomerID() != ravi {
		t.Fatal("set_customer must put the customer on the sale")
	}
	body = h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlayHdr).Body.String()
	if !strings.Contains(body, `data-testid="overlay-customer-on-sale"`) || strings.Contains(body, `/api/pos/plugin-view/customer`) {
		t.Fatal("with the customer on the sale, the overlay shows 'On the sale' and no button")
	}
	// Revoking customers:pick stops the button at once.
	if _, err := h.d.Db.Exec(`UPDATE plugin_permissions SET granted = 0 WHERE permission = ?`, plugins.CustomersPickPermission); err != nil {
		t.Fatal(err)
	}
	if r := h.doAs(http.MethodPost, "/api/pos/plugin-view/customer", set, nil, map[string]string{"HX-Request": "true"}); r.Code != http.StatusForbidden {
		t.Fatalf("after revoke = %d, want 403", r.Code)
	}
	bad := url.Values{"plugin": {viewPluginID}, "customer": {ravi}, "sig": {"00"}}
	if r := h.doAs(http.MethodPost, "/api/pos/plugin-view/customer", bad, nil, nil); r.Code != http.StatusForbidden {
		t.Fatalf("bad signature = %d, want 403", r.Code)
	}
}

func TestCustomerCard_PickedCustomerReadableByItsPicker(t *testing.T) {
	customerRecents = recentPicks{}
	mux, _, _ := cardRig(t)
	if code := custDoAs(mux, cardCashier, http.MethodGet, "/ui/customer-card/c-pat", nil).Code; code != http.StatusForbidden {
		t.Fatalf("before a pick = %d, want 403", code)
	}
	if r := custDoAs(mux, cardCashier, http.MethodPost, "/api/customers/recent", url.Values{"customer_id": {"c-pat"}}); r.Code != http.StatusOK {
		t.Fatalf("record pick = %d", r.Code)
	}
	if code := custDoAs(mux, cardCashier, http.MethodGet, "/ui/customer-card/c-pat", nil).Code; code != http.StatusOK {
		t.Fatalf("after a pick = %d, want 200", code)
	}
	if code := custDoAs(mux, cardCashier, http.MethodGet, "/ui/customer-card/c-lee/notes", nil).Code; code != http.StatusForbidden {
		t.Fatalf("another customer = %d, want 403", code)
	}
	rec := custDoAs(mux, cardCashier, http.MethodGet, "/api/customers/recent", nil)
	if !strings.Contains(rec.Body.String(), "Pat Example") || strings.Contains(rec.Body.String(), "pat@example.com") || strings.Contains(rec.Body.String(), "900123") {
		t.Fatalf("recent = %s, want the name and tail only", rec.Body.String())
	}
	if r := custDoAs(mux, cardCashier, http.MethodPost, "/api/customers/recent", url.Values{"customer_id": {"nope"}}); r.Code != http.StatusNotFound {
		t.Fatalf("recording an unknown id = %d, want 404", r.Code)
	}
}

func TestRecentPicks_BoundedPerUserAndUsers(t *testing.T) {
	var p recentPicks
	now := time.Now()
	for i := 0; i < 9; i++ {
		p.add("u", string(rune('a'+i)), now.Add(time.Duration(i)*time.Second))
	}
	if l := p.list("u", now.Add(time.Minute)); len(l) != recentPicksPerUser || l[0] != "i" {
		t.Fatalf("list = %v, want the %d newest, newest first", l, recentPicksPerUser)
	}
	if l := p.list("u", now.Add(25*time.Hour)); len(l) != 0 {
		t.Fatalf("after a day: %v, want none", l)
	}
	for i := 0; i < recentPicksUsers+10; i++ {
		p.add("user"+string(rune(i)), "x", now)
	}
	if len(p.m) > recentPicksUsers {
		t.Fatalf("%d users kept, cap %d", len(p.m), recentPicksUsers)
	}
}

var _ = pos.Config{}
