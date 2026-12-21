package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/settings"
)

// G4 (ADR-0121 s7 amendment, 2026-12-15): the payments.providers slot, a card
// per installed payment plugin on Settings > Payments > Card readers.

func providersHarness(t *testing.T) *slotHarness {
	t.Helper()
	h := newSlotHarness(t)
	db := h.d.Db
	if h.d.Settings == nil {
		h.d.Settings = settings.NewStore(db) // the harness has none; the slot gate reads the till's role
	}
	if _, err := db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,config_json) VALUES
		('q1',?,'page','setup','/plugin/views/setup','Views setup','{"view":"views.setup","content_slot":"payments.providers"}'),
		('q2',?,'page','setup','/plugin/other/setup','Other setup','{"view":"other.setup","content_slot":"payments.providers"}')`, viewPluginID, slotOtherID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{viewPluginID, slotOtherID} {
		if _, err := db.Exec(`INSERT INTO plugin_permissions(id,plugin_id,permission,granted) VALUES(?,?,?,1)`, id+"p-prov", id, "ui:slot:payments.providers"); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestProvidersSlot_OneCardPerPaymentPluginInStableOrder(t *testing.T) {
	h := providersHarness(t)
	h.answerWith(slotDoc("VIEWS"))
	h.otherWith(slotDoc("OTHER"), 60*time.Millisecond)
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	o, v := strings.Index(body, "OTHER title"), strings.Index(body, "VIEWS title")
	if o < 0 || v < 0 || o > v || strings.Count(body, "<section") != 2 {
		t.Fatalf("want two cards in (plugin id, entry key) order:\n%s", body)
	}
	if got := h.lastPay["view"]; got != "views.setup" {
		t.Errorf("asked view %v", got)
	}
}

func TestProvidersSlot_EmptyDocumentHidesTheCard(t *testing.T) {
	h := providersHarness(t)
	h.answerWith(slotDoc("VIEWS"))
	h.otherWith(`{"document":{"version":1,"components":[]}}`, 0)
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	body := rec.Body.String()
	if strings.Contains(body, "Other setup") || !strings.Contains(body, "VIEWS title") || strings.Count(body, "<section") != 1 {
		t.Fatalf("an empty document must hide its card:\n%s", body)
	}
	// Every card empty: nothing drawn at all.
	h.answerWith(`{"document":{"version":1,"components":[]}}`)
	if rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true); strings.TrimSpace(rec.Body.String()) != "" {
		t.Errorf("all cards empty must draw nothing: %q", rec.Body.String())
	}
}

func TestProvidersSlot_CapAndSlowPluginSkipped(t *testing.T) {
	h := providersHarness(t)
	shortenSlotTimeout(t, 100*time.Millisecond)
	h.answerWith(slotDoc("VIEWS"))
	h.otherWith(slotDoc("OTHER"), 400*time.Millisecond) // slower than the slot's bound
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "OTHER title") || !strings.Contains(body, "VIEWS title") {
		t.Fatalf("a slow plugin is skipped, the page is never blocked: %d\n%s", rec.Code, body)
	}
	if pluginSlotCap("payments.providers") != 24 || pluginSlotCap("reports.panels") != 8 {
		t.Errorf("caps = %d / %d, want 24 / 8", pluginSlotCap("payments.providers"), pluginSlotCap("reports.panels"))
	}
}

func TestProvidersSlot_PluginWithoutTheGrantIsNeverAsked(t *testing.T) {
	h := providersHarness(t)
	h.answerWith(slotDoc("VIEWS"))
	h.otherWith(slotDoc("OTHER"), 0)
	h.revokePerm("ui:slot:payments.providers") // revokes the views plugin's grant
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	if strings.Contains(rec.Body.String(), "VIEWS title") || !strings.Contains(rec.Body.String(), "OTHER title") {
		t.Fatalf("grant not honoured:\n%s", rec.Body.String())
	}
}

func TestProvidersSlot_GateIsManagerOnAMainOrStandaloneTillOnly(t *testing.T) {
	h := providersHarness(t)
	h.answerWith(slotDoc("VIEWS"))
	h.otherWith(slotDoc("OTHER"), 0)
	// An additional till (joined, role recorded) never draws it.
	ctx := t.Context()
	_ = h.d.Settings.Set(ctx, "sync.primary_url", "http://main.local:8080")
	_ = h.d.Settings.Set(ctx, tillRoleSettingsKey, data.TillRoleSatellite)
	if rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "<section") {
		t.Errorf("additional till = %d, want 403 and no cards", rec.Code)
	}
	_ = h.d.Settings.Set(ctx, "sync.primary_url", "")
	if rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true); rec.Code != http.StatusOK {
		t.Fatalf("standalone = %d", rec.Code)
	}
	func() {
		defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
		if rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true); rec.Code != http.StatusForbidden {
			t.Errorf("reader app = %d, want 403", rec.Code)
		}
	}()
	// The entry's own route is gated by the same rule (an action cannot be posted around it).
	_ = h.d.Settings.Set(ctx, "sync.primary_url", "http://main.local:8080")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/plugin/views/setup", nil)
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("the entry's route on an additional till = %d, want 403/404", rec.Code)
	}
}

func TestProvidersSlot_CashierIsRefused(t *testing.T) {
	h := providersHarness(t)
	t.Setenv("UT_AUTH", "on")
	h.d.AuthSvc = auth.NewService(h.d.Db)
	req := httptest.NewRequest(http.MethodGet, "/ui/slot/payments.providers", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, auth.WithUser(req, auth.User{ID: "c1", Role: "cashier"}))
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "<section") {
		t.Errorf("cashier = %d", rec.Code)
	}
}

// The slot is drawn on Card readers only: the card readers page loads it, the
// Settings landing page and the Tap to Pay page do not.
func TestProvidersSlot_HostIsCardReadersOnly(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/ui/pages/card_readers.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "/ui/slot/payments.providers") {
		t.Error("card_readers.html does not load the slot")
	}
	for _, f := range []string{"web/ui/pages/settings.html", "web/ui/pages/tap_settings.html"} {
		if b, err := os.ReadFile(f); err == nil && strings.Contains(string(b), "payments.providers") {
			t.Errorf("%s must not draw the slot (Card readers only)", f)
		}
	}
}

func TestProvidersSlot_CardReadersPageOffersItOnlyWhereItCanWork(t *testing.T) {
	mux, dp := authRig(t)
	mgr := seedDataAPIManager(t, dp.Db)
	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/settings/card-readers", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, auth.User{ID: mgr, Role: "manager"}))
		if rec.Code != http.StatusOK {
			t.Fatalf("page = %d", rec.Code)
		}
		return rec.Body.String()
	}
	if !strings.Contains(get(), "/ui/slot/payments.providers") {
		t.Error("a standalone till's Card readers page must load the slot")
	}
	_ = dp.Settings.Set(t.Context(), "sync.primary_url", "http://main.local:8080")
	_ = dp.Settings.Set(t.Context(), tillRoleSettingsKey, data.TillRoleSatellite)
	if strings.Contains(get(), "/ui/slot/payments.providers") {
		t.Error("an additional till must not load the slot")
	}
}

// The collapsed header line is the status of the CURRENT document: an action
// or refresh answer swaps it out of band, so it never shows the first load's
// status next to a body that moved on.
func TestProvidersSlot_CollapsedSummaryFollowsTheLiveDocument(t *testing.T) {
	h := providersHarness(t)
	h.answerWith(slotDoc("Stripe is not connected."))
	h.otherWith(slotDoc("OTHER"), 0)
	body := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true).Body.String()
	m := regexp.MustCompile(`<span id="(plugin-slot-payments-providers-[0-9a-f]+)-summary"[^>]*><bdi>Stripe is not connected\.</bdi>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("first load must draw the summary in an addressable span:\n%s", body)
	}
	panel := m[1]

	h.answerWith(slotDoc("Stripe is connected."))
	req := httptest.NewRequest(http.MethodPost, "/plugin/views/setup", strings.NewReader(url.Values{"_action": {"refresh"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", panel)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	out := rec.Body.String()
	want := `<span id="` + panel + `-summary" class="muted plugin-slot-summary" hx-swap-oob="innerHTML"><bdi>Stripe is connected.</bdi></span>`
	if !strings.Contains(out, want) {
		t.Fatalf("action answer must refresh the collapsed summary out of band, want %s in:\n%s", want, out)
	}

	h.answerWith(slotDoc("Connecting Stripe..."))
	rec = h.panelGet("/plugin/views/setup", panel)
	if !strings.Contains(rec.Body.String(), `<bdi>Connecting Stripe...</bdi>`) || !strings.Contains(rec.Body.String(), `id="`+panel+`-summary"`) {
		t.Fatalf("a panel refresh must refresh the summary too:\n%s", rec.Body.String())
	}
}

// A collapsed card shows the plugin's label once (the toggle title): the body
// does not repeat it as a heading, on first load or after an action, and the
// status summary is hidden while the card is open.
func TestProvidersSlot_OpenCardShowsTheLabelOnceAndNoSecondStatus(t *testing.T) {
	h := providersHarness(t)
	noTitle := func(text string) string {
		return `{"document":{"version":1,"components":[{"type":"text","text":{"literal":"` + text + `"}},{"type":"button","action":"refresh","label":{"literal":"Refresh"}}]}}`
	}
	h.answerWith(noTitle("Stripe is not connected."))
	h.otherWith(noTitle("OTHER"), 0)
	body := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true).Body.String()
	if strings.Contains(body, "plugin-view-title") {
		t.Fatalf("the card label is the toggle title: the body must not draw it again:\n%s", body)
	}
	if !strings.Contains(body, "Views setup") {
		t.Fatalf("the toggle title is missing")
	}
	m := regexp.MustCompile(`id="(plugin-slot-payments-providers-[0-9a-f]+)-summary"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no summary span")
	}
	req := httptest.NewRequest(http.MethodPost, "/plugin/views/setup", strings.NewReader(url.Values{"_action": {"refresh"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", m[1])
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "plugin-view-title") {
		t.Fatalf("an action answer must not bring the label back as a heading:\n%s", rec.Body.String())
	}
	css, err := os.ReadFile("web/public/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "details[open] > summary .plugin-slot-summary") {
		t.Errorf("the summary must be hidden while the card is open (app.css)")
	}
}
