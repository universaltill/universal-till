package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// withDiagnosticsTestState isolates the process-wide diagnostics state
// (session flag, ring, pending dir) for one test and leaves no session
// behind for the next.
func withDiagnosticsTestState(t *testing.T) {
	t.Helper()
	orig := diagnostics.PendingDir
	diagnostics.PendingDir = t.TempDir()
	_, _ = diagnostics.Stop(context.Background(), noopKV{}, diagnostics.EndedStopped)
	resetPeriodicTableClaimDedup()
	t.Cleanup(func() {
		_, _ = diagnostics.Stop(context.Background(), noopKV{}, diagnostics.EndedStopped)
		resetPeriodicTableClaimDedup()
		diagnostics.PendingDir = orig
	})
}

// resetPeriodicTableClaimDedup clears tables_claim_proxy.go's package-level
// periodic-reaffirm emit cache (ut-docs#2234), so one test's suppression
// state can never leak into the next.
func resetPeriodicTableClaimDedup() {
	periodicClaimEmitMu.Lock()
	defer periodicClaimEmitMu.Unlock()
	periodicClaimEmitLast = map[string]periodicClaimEmit{}
}

type noopKV struct{}

func (noopKV) Get(context.Context, string) (string, bool, error) { return "", false, nil }
func (noopKV) Set(context.Context, string, string) error         { return nil }

// fakeActivateCloud answers /v1/stores/diagnostics/activate with the given
// status/code (200 = success with a fixed session id).
func fakeActivateCloud(t *testing.T, status int, code string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stores/diagnostics/activate" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": "x"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"session_id": "0f3c2a1b-9d8e-4f7a-b6c5-d4e3f2a1b0c9"}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newDiagnosticsDeps(t *testing.T, cloudURL string) (*http.ServeMux, *common.Deps) {
	t.Helper()
	withDiagnosticsTestState(t)
	mux, _, d := newFullAuthDeps(t)
	d.Cfg.Marketplace.EndpointURL = cloudURL
	d.Cfg.Marketplace.StoreID = "store-1"
	d.Cfg.Marketplace.MerchantToken = "tok-1"
	registerDiagnosticsSettings(mux, d)
	return mux, d
}

func getAs(mux *http.ServeMux, path string, user *auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func auditActions(t *testing.T, d *common.Deps, action string) int {
	t.Helper()
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatalf("count audit %s: %v", action, err)
	}
	return n
}

// Activation is gated by the PLAIN "settings" role check (canPerform) that
// every ordinary settings mutation uses — a cashier is refused flat, no
// elevation prompt — and on success the session lands in the settings
// store (so it survives restart), the card re-renders ON, the nav chip is
// pushed out-of-band, and an audit row is written.
func TestDiagnosticsActivate_ManagerGateAndPersistence(t *testing.T) {
	cloud := fakeActivateCloud(t, http.StatusOK, "")
	mux, d := newDiagnosticsDeps(t, cloud.URL)
	// ut-docs#2235: emitDiagnosticsInventory's Environment event must carry
	// whatever diagnostics.DeviceModel() currently reports (wired from
	// Android's Build.MODEL via mobile.SetDeviceModel on a real device; a
	// desktop/service test process never calls that setter, so exercise the
	// wiring directly here).
	diagnostics.SetDeviceModel("Pixel-Test-9")
	t.Cleanup(func() { diagnostics.SetDeviceModel("") })

	rec := postForm(mux, "/api/settings/diagnostics/activate", url.Values{"code": {"abc"}}, &cashUser)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier activate: code=%d body=%s, want 403", rec.Code, rec.Body.String())
	}
	if diagnostics.Active() {
		t.Fatal("cashier activated diagnostics")
	}

	rec = postForm(mux, "/api/settings/diagnostics/activate", url.Values{"code": {" abc123 "}}, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager activate: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !diagnostics.Active() {
		t.Fatal("not active after a successful redemption")
	}
	if v, _, _ := d.Settings.Get(t.Context(), "diagnostics.active"); v != "true" {
		t.Fatalf("diagnostics.active = %q, want true (persisted in the settings store)", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), "diagnostics.session_id"); v != "0f3c2a1b-9d8e-4f7a-b6c5-d4e3f2a1b0c9" {
		t.Fatalf("diagnostics.session_id = %q", v)
	}
	if !strings.Contains(body, `data-testid="diagnostics-on"`) || !strings.Contains(body, "Diagnostic mode: ON since") {
		t.Fatalf("card must render ON with the since-date, got %s", body)
	}
	if !strings.Contains(body, `data-testid="diagnostics-stop"`) {
		t.Fatalf("card must render the local stop control, got %s", body)
	}
	if !strings.Contains(body, `id="diagnostics-chip" hx-swap-oob="innerHTML"`) || !strings.Contains(body, `data-testid="diagnostics-chip-on"`) {
		t.Fatalf("activation must push the nav chip out-of-band, got %s", body)
	}
	if strings.Contains(body, "abc123") {
		t.Fatalf("the activation code must never be echoed back, got %s", body)
	}
	if auditActions(t, d, "diagnostics_activated") != 1 {
		t.Fatal("activation must write an audit row")
	}

	// Inventory events (environment + plugin state) are emitted on
	// activation so the session opens with the till's identity.
	_, events := diagnostics.RecentForIssueReport()
	var sawEnv bool
	for _, raw := range events {
		var obj map[string]any
		_ = json.Unmarshal(raw, &obj)
		if obj["type"] == "environment" {
			sawEnv = true
			if obj["device_model"] != "Pixel-Test-9" {
				t.Fatalf("environment event device_model = %v, want the diagnostics.DeviceModel() value (ut-docs#2235)", obj["device_model"])
			}
		}
	}
	if !sawEnv {
		t.Fatalf("activation must emit the environment inventory event, got %d events", len(events))
	}
}

// Each documented failure maps to a localized message on the card; the
// code is never echoed, and nothing is activated.
func TestDiagnosticsActivate_ErrorsAreLocalized(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
		key    string
	}{
		{"invalid", http.StatusForbidden, "invalid_code", "settings.diagnostics.err_invalid_code"},
		{"used", http.StatusConflict, "code_unavailable", "settings.diagnostics.err_code_unavailable"},
		{"unauthorized", http.StatusUnauthorized, "unauthorized", "settings.diagnostics.err_unauthorized"},
		// A documented-but-not-specially-handled cloud error (e.g. this
		// 400) is a real answer from a reachable cloud, so it must NOT
		// map to err_unreachable (that would be false — the cloud did
		// respond) — it maps to the generic err_refused instead
		// (ut-docs#2169 review).
		{"other 4xx", http.StatusBadRequest, "invalid_request", "settings.diagnostics.err_refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cloud := fakeActivateCloud(t, tc.status, tc.code)
			mux, _ := newDiagnosticsDeps(t, cloud.URL)
			rec := postForm(mux, "/api/settings/diagnostics/activate", url.Values{"code": {"zzz"}}, &mgrUser)
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d (an htmx swap target answers 200 with the message)", rec.Code)
			}
			// html/template escapes the apostrophe in "till's", so compare
			// against the escaped form the browser actually receives.
			want := template.HTMLEscapeString(httpx.T("en", tc.key))
			if !strings.Contains(rec.Body.String(), want) || strings.Contains(rec.Body.String(), "zzz") {
				t.Fatalf("body = %s, want %q and no echoed code", rec.Body.String(), want)
			}
			if diagnostics.Active() {
				t.Fatal("activated despite the cloud refusing")
			}
		})
	}

	// Unregistered till: refused before any network call.
	mux, d := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	d.Cfg.Marketplace.MerchantToken = ""
	rec := postForm(mux, "/api/settings/diagnostics/activate", url.Values{"code": {"zzz"}}, &mgrUser)
	if !strings.Contains(rec.Body.String(), httpx.T("en", "settings.diagnostics.err_not_registered")) {
		t.Fatalf("unregistered: %s", rec.Body.String())
	}
	// Blank code: refused before any network call.
	rec = postForm(mux, "/api/settings/diagnostics/activate", url.Values{"code": {"  "}}, &mgrUser)
	if !strings.Contains(rec.Body.String(), httpx.T("en", "settings.diagnostics.err_code_required")) {
		t.Fatalf("blank code: %s", rec.Body.String())
	}

	// Genuinely unreachable (registered, but the endpoint refuses the TCP
	// connection outright — no CloudError at all, unlike every case
	// above where the cloud DID answer with a documented error code).
	// err_unreachable is reserved for exactly this shape (ut-docs#2169
	// review) — none of the answered-4xx cases above may map to it.
	mux2, _ := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	rec2 := postForm(mux2, "/api/settings/diagnostics/activate", url.Values{"code": {"zzz"}}, &mgrUser)
	if !strings.Contains(rec2.Body.String(), httpx.T("en", "settings.diagnostics.err_unreachable")) {
		t.Fatalf("unreachable cloud: %s", rec2.Body.String())
	}
}

// Local stop: first POST shows the disposition (how many unsent batches /
// events will be discarded) and changes nothing; the confirming POST turns
// it off immediately (no cloud involved — the endpoint here is a dead
// port), discards the queue, clears the chip and writes an audit row.
func TestDiagnosticsStop_ShowsDispositionThenDiscards(t *testing.T) {
	mux, d := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	if err := diagnostics.Activate(t.Context(), d.Settings, "sess-local", time.Now()); err != nil {
		t.Fatal(err)
	}
	diagnostics.Emit(diagnostics.Gap{DroppedCount: 1})
	if err := diagnostics.Flush(t.Context(), d.Settings); err != nil {
		t.Fatal(err)
	}
	diagnostics.Emit(diagnostics.Gap{DroppedCount: 2}) // in the ring only

	if rec := postForm(mux, "/api/settings/diagnostics/stop", url.Values{"confirm": {"1"}}, &cashUser); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier stop: code=%d", rec.Code)
	}
	if !diagnostics.Active() {
		t.Fatal("cashier stopped diagnostics")
	}

	rec := postForm(mux, "/api/settings/diagnostics/stop", nil, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop (confirm step): code=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `data-testid="diagnostics-stop-confirm"`) || !strings.Contains(body, "1 unsent batch") || !strings.Contains(body, "2 events") {
		t.Fatalf("confirm step must state the disposition (1 batch, 2 events), got %s", body)
	}
	if !diagnostics.Active() {
		t.Fatal("the confirm step must not stop anything yet")
	}
	if b, _ := diagnostics.PendingSummary(); b != 1 {
		t.Fatal("the confirm step must not discard anything yet")
	}
	// Cancel backs out of the confirmation: still on, nothing discarded.
	rec = postForm(mux, "/api/settings/diagnostics/cancel-stop", nil, &mgrUser)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `data-testid="diagnostics-stop-confirm"`) || !strings.Contains(rec.Body.String(), `data-testid="diagnostics-stop"`) {
		t.Fatalf("cancel-stop: code=%d body=%s, want the plain ON card back", rec.Code, rec.Body.String())
	}
	if !diagnostics.Active() {
		t.Fatal("cancel-stop stopped diagnostics")
	}

	rec = postForm(mux, "/api/settings/diagnostics/stop", url.Values{"confirm": {"1"}}, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop: code=%d body=%s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if diagnostics.Active() {
		t.Fatal("still active after the confirmed stop")
	}
	if v, _, _ := d.Settings.Get(t.Context(), "diagnostics.active"); v != "false" {
		t.Fatalf("diagnostics.active = %q, want false", v)
	}
	if pending, _ := diagnostics.Pending(); len(pending) != 0 {
		t.Fatalf("pending batches survived the stop: %+v", pending)
	}
	if !strings.Contains(body, `data-testid="diagnostics-off"`) || !strings.Contains(body, `data-testid="diagnostics-stopped-notice"`) {
		t.Fatalf("card must render OFF with the stopped notice, got %s", body)
	}
	if !strings.Contains(body, `id="diagnostics-chip" hx-swap-oob="innerHTML"></span>`) {
		t.Fatalf("stop must clear the nav chip out-of-band, got %s", body)
	}
	if auditActions(t, d, "diagnostics_stopped") != 1 {
		t.Fatal("stop must write an audit row")
	}
	if v, _, _ := d.Settings.Get(t.Context(), "diagnostics.stop_report"); v != "sess-local" {
		t.Fatalf("stop_report = %q, want the stopped session queued for the next cloudsync tick", v)
	}
}

// The nav chip renders empty while inactive (the chips' shared zero-state
// convention) and, while active, for EVERY role — it is a disclosure that
// capture is on, not a manager control — linking to the Settings card only
// for a session that may open it.
func TestDiagnosticsChip(t *testing.T) {
	mux, d := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	if rec := getAs(mux, "/ui/diagnostics-chip", &cashUser); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("inactive chip: code=%d body=%q, want empty 200", rec.Code, rec.Body.String())
	}
	if err := diagnostics.Activate(t.Context(), d.Settings, "sess-chip", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := getAs(mux, "/ui/diagnostics-chip", &cashUser)
	body := rec.Body.String()
	if !strings.Contains(body, `data-testid="diagnostics-chip-on"`) || !strings.Contains(body, "nav-badge") {
		t.Fatalf("cashier must still see the active indicator, got %s", body)
	}
	if strings.Contains(body, `href="/settings#settings-diagnostics"`) {
		t.Fatalf("cashier chip must not link to a page that 403s them, got %s", body)
	}
	rec = getAs(mux, "/ui/diagnostics-chip", &mgrUser)
	if !strings.Contains(rec.Body.String(), `href="/settings#settings-diagnostics"`) {
		t.Fatalf("manager chip must link to the Settings card, got %s", rec.Body.String())
	}
}

// The Settings page carries the card (and its sidebar row) for a manager
// only — same gating as the Report-an-issue card.
func TestSettingsPage_DiagnosticsCardGated(t *testing.T) {
	mux, _ := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	if body := getAs(mux, "/settings", &mgrUser).Body.String(); !strings.Contains(body, `id="settings-diagnostics"`) || !strings.Contains(body, `data-testid="diagnostics-off"`) {
		t.Fatalf("manager /settings lacks the diagnostics card")
	}
	if body := getAs(mux, "/settings", &cashUser).Body.String(); strings.Contains(body, `id="settings-diagnostics"`) || strings.Contains(body, "Diagnostic mode") {
		t.Fatalf("cashier /settings leaks the diagnostics card")
	}
}

// ut-docs#2235 (review finding on ut-docs#2169): diagnosticsViewFor's
// diagnostics.PendingSummary() unmarshals every pending batch file on disk
// and must only run when the page will actually render the card — i.e. for
// a manager. This is the outer, page-level guard of that precondition — a
// cashier's rendered GET /settings carries no trace of the pending-batch
// state, and a manager's still shows the correct count — but the HTML
// alone can't distinguish "PendingSummary ran and the card is merely
// hidden" from "PendingSummary never ran"; both look identical to a
// cashier's response, since #settings-diagnostics is template-gated on
// isManager regardless of what diagnosticsViewIfManager returns. The
// actual proof that the disk scan is skipped for a cashier is
// TestDiagnosticsViewIfManager below, which asserts on the returned Go
// value directly instead of the rendered page; this test exists alongside
// it to guard the page-level behavior the fix is actually for.
func TestSettingsPage_DiagnosticsPendingSummaryOnlyComputedForManager(t *testing.T) {
	mux, d := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	if err := diagnostics.Activate(t.Context(), d.Settings, "sess-pending", time.Now()); err != nil {
		t.Fatal(err)
	}
	// Queue one event and flush it to an on-disk batch, so PendingSummary
	// would report a nonzero count if (and only if) it actually ran.
	diagnostics.Emit(diagnostics.Gap{DroppedCount: 1})
	if err := diagnostics.Flush(t.Context(), d.Settings); err != nil {
		t.Fatal(err)
	}
	if b, _ := diagnostics.PendingSummary(); b != 1 {
		t.Fatalf("setup: PendingSummary = %d batches, want 1", b)
	}

	cashierHTML := getAs(mux, "/settings", &cashUser).Body.String()
	if strings.Contains(cashierHTML, `id="settings-diagnostics"`) {
		t.Fatal("cashier /settings leaks the diagnostics card")
	}
	if strings.Contains(cashierHTML, "unsent batch") {
		t.Fatal("cashier /settings leaks the pending-batch count text somewhere outside the gated card")
	}

	pendingCountWant := template.HTMLEscapeString(httpx.T("en", "settings.diagnostics.pending_count"))
	// The locale value is a printf template ("%d unsent batches..."); the
	// literal substring below the %d verb is enough to prove the real
	// (non-zero-value) view rendered, without depending on printf's exact
	// formatting of the count.
	pendingCountWant = strings.SplitN(pendingCountWant, "%d", 2)[1]
	managerHTML := getAs(mux, "/settings", &mgrUser).Body.String()
	if !strings.Contains(managerHTML, `id="settings-diagnostics"`) {
		t.Fatal("manager /settings lacks the diagnostics card")
	}
	if !strings.Contains(managerHTML, pendingCountWant) {
		t.Fatalf("manager /settings lacks the pending-batch count, want substring %q in %s", pendingCountWant, managerHTML)
	}
}

// TestDiagnosticsViewIfManager is the direct unit-level proof behind
// TestSettingsPage_DiagnosticsPendingSummaryOnlyComputedForManager above:
// isManager=false must short-circuit BEFORE diagnosticsViewFor (and so
// before its diagnostics.PendingSummary() disk scan) ever runs, returning
// the zero-value view outright, while isManager=true still computes and
// returns the real one.
func TestDiagnosticsViewIfManager(t *testing.T) {
	_, d := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	if err := diagnostics.Activate(t.Context(), d.Settings, "sess-gate", time.Now()); err != nil {
		t.Fatal(err)
	}
	diagnostics.Emit(diagnostics.Gap{DroppedCount: 1})
	if err := diagnostics.Flush(t.Context(), d.Settings); err != nil {
		t.Fatal(err)
	}

	if got := diagnosticsViewIfManager(t.Context(), d, "en", false); got != (diagnosticsView{}) {
		t.Fatalf("isManager=false must yield the zero-value view without calling diagnosticsViewFor/PendingSummary, got %+v", got)
	}
	got := diagnosticsViewIfManager(t.Context(), d, "en", true)
	if !got.Active || got.PendingBatches != 1 {
		t.Fatalf("isManager=true must yield the real view, got %+v", got)
	}
}

// diagnostics' order_status vocabulary is restated (not imported) so that
// package stays leaf-level; this pins it to pos's real constants.
func TestOrderStatusEnumMatchesPOS(t *testing.T) {
	want := []string{pos.OrderStatusNew, pos.OrderStatusPreparing, pos.OrderStatusReady, pos.OrderStatusCollected, pos.OrderStatusCancelled}
	got := diagnostics.EnumValues("order_status", "status")
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("diagnostics order_status.status = %v, pos = %v", got, want)
	}
}

// seedTaxRateAskHook registers the seeded UK-VAT test plugin for the
// tax.rate.ask hook (SubscribeWithHandler refuses an event the plugin's
// manifest never declared).
func seedTaxRateAskHook(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active)
	   VALUES ('hook-tax-ask', 'com.universaltill.tax-uk', 'tax.rate.ask', 'tax.rate', 1)`); err != nil {
		t.Fatalf("seed tax.rate.ask hook: %v", err)
	}
}

func ringEventsOfType(t *testing.T, typ string) []map[string]any {
	t.Helper()
	_, events := diagnostics.RecentForIssueReport()
	var out []map[string]any
	for _, raw := range events {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		if obj["type"] == typ {
			out = append(out, obj)
		}
	}
	return out
}

// tax_hook wiring: a cache miss and the following cache hit each emit a
// plugin_ask event carrying the plugin identity, cache flag, generation,
// duration, a correlation id and the outcome CATEGORY — never the payload
// or the response.
func TestTaxHookEmitsPluginAsk(t *testing.T) {
	withDiagnosticsTestState(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)
	seedChargePolicyPlugin(t, db) // an installed plugin with events:receive granted
	seedTaxRateAskHook(t, db)
	kv := data.NewSettingsRepo(db)
	if err := diagnostics.Activate(t.Context(), kv, "sess-tax", time.Now()); err != nil {
		t.Fatal(err)
	}
	bus := plugins.SharedBus(db)
	t.Cleanup(bus.ResetSubscribers)
	bus.ResetSubscribers()
	if _, err := bus.SubscribeWithHandler(context.Background(), "com.universaltill.tax-uk", []string{taxRateAskEvent},
		func(context.Context, plugins.Event) (json.RawMessage, error) {
			return json.RawMessage(`{"rate_bp":700,"debug":"PIN 4321 card tok_4242424242424242"}`), nil
		}); err != nil {
		t.Fatal(err)
	}
	asker := &pluginTaxRateAsker{db: db}
	line := pos.BasketLine{ItemID: "itm1", TaxCodeID: "tax_std", TaxRateBP: 2000}
	for i := 0; i < 2; i++ {
		if rate, ok, _ := asker.AskTaxRateBP(line, "takeaway"); !ok || rate != 700 {
			t.Fatalf("ask %d: rate=%d ok=%v", i, rate, ok)
		}
	}
	evs := ringEventsOfType(t, "plugin_ask")
	if len(evs) != 2 {
		t.Fatalf("plugin_ask events = %d, want 2 (miss then hit)", len(evs))
	}
	miss, hit := evs[0], evs[1]
	if miss["cache_hit"] != false || hit["cache_hit"] != true {
		t.Fatalf("cache flags: miss=%v hit=%v", miss["cache_hit"], hit["cache_hit"])
	}
	if miss["plugin_id"] != "com.universaltill.tax-uk" || miss["plugin_version"] != "1.0.0" || miss["event"] != taxRateAskEvent {
		t.Fatalf("identity: %v", miss)
	}
	if miss["outcome"] != diagnostics.OutcomeAnswer || hit["outcome"] != diagnostics.OutcomeAnswer {
		t.Fatalf("outcomes: %v / %v", miss["outcome"], hit["outcome"])
	}
	if cid, _ := miss["correlation_id"].(string); cid == "" {
		t.Fatalf("missing correlation id: %v", miss)
	}
	for _, ev := range evs {
		raw := leakScanJSON(t, ev)
		if strings.Contains(raw, "4321") || strings.Contains(raw, "tok_") || strings.Contains(raw, "700") {
			t.Fatalf("plugin_ask leaked payload/response content: %s", raw)
		}
	}
}

// leakScanJSON renders a ring event for a "did any payload/response content
// leak into it" substring scan, with the fields that legitimately carry
// arbitrary digits stripped first: correlation_id is a random UUID, at/
// duration_ms/generation are clocks and counters, and a caller names any
// further random-id field of its own event shape (table_id). Scanning them
// made the check flaky — main went red on 2026-09-16 because a correlation
// id happened to contain "700", the rate the test's plugin answers with.
// Every content-bearing field is still scanned.
func leakScanJSON(t *testing.T, ev map[string]any, moreVolatile ...string) string {
	t.Helper()
	volatile := map[string]bool{"correlation_id": true, "at": true, "duration_ms": true, "generation": true}
	for _, k := range moreVolatile {
		volatile[k] = true
	}
	scrubbed := make(map[string]any, len(ev))
	for k, v := range ev {
		if volatile[k] {
			continue
		}
		scrubbed[k] = v
	}
	raw, err := json.Marshal(scrubbed)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The "clean no_opinion" that motivated ADR-0092 is exactly what must be
// visible: an empty answer is emitted as outcome no_opinion.
func TestTaxHookEmitsNoOpinion(t *testing.T) {
	withDiagnosticsTestState(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)
	seedChargePolicyPlugin(t, db)
	seedTaxRateAskHook(t, db)
	if err := diagnostics.Activate(t.Context(), data.NewSettingsRepo(db), "sess-tax2", time.Now()); err != nil {
		t.Fatal(err)
	}
	bus := plugins.SharedBus(db)
	t.Cleanup(bus.ResetSubscribers)
	bus.ResetSubscribers()
	if _, err := bus.SubscribeWithHandler(context.Background(), "com.universaltill.tax-uk", []string{taxRateAskEvent},
		func(context.Context, plugins.Event) (json.RawMessage, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	asker := &pluginTaxRateAsker{db: db}
	if _, ok, _ := asker.AskTaxRateBP(pos.BasketLine{ItemID: "itm1", TaxCodeID: "tax_std", TaxRateBP: 2000}, "takeaway"); ok {
		t.Fatal("expected no opinion")
	}
	evs := ringEventsOfType(t, "plugin_ask")
	if len(evs) != 1 || evs[0]["outcome"] != diagnostics.OutcomeNoOpinion {
		t.Fatalf("events = %v, want one no_opinion", evs)
	}
}

// Table claim wiring: the write-through helper emits the outcome with the
// table ID only — never the label.
func TestClaimTableWriteThroughEmitsTableAssignment(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-table", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "Window Seat PIN 4321")
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, false); err != nil || !claimed {
		t.Fatalf("first claim: %v %v", claimed, err)
	}
	// A second local claim of a table THIS till holds is a refresh (the
	// own-'' row disjunct, ut-docs#1704), so to exercise the refused
	// outcome another, still-live till must hold it: release ours, then
	// let a fresh replica claim it.
	if err := repo.ReleaseTableClaim(context.Background(), tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO tills (id, name, bearer_hash, last_seen_at) VALUES ('till-other', 'Other', 'bh-o', ?)`, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if claimed, err := repo.ClaimTableForTill(context.Background(), tableID, "till-other", time.Now().Add(-time.Hour)); err != nil || !claimed {
		t.Fatalf("other till's claim: %v %v", claimed, err)
	}
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, false); err != nil || claimed {
		t.Fatalf("second claim: claimed=%v err=%v, want refused", claimed, err)
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 2 {
		t.Fatalf("table_assignment events = %d, want 2", len(evs))
	}
	if evs[0]["table_id"] != tableID || evs[0]["outcome"] != diagnostics.TableOutcomeClaimed || evs[0]["via"] != diagnostics.ViaLocal {
		t.Fatalf("first: %v", evs[0])
	}
	if evs[1]["outcome"] != diagnostics.TableOutcomeRefused {
		t.Fatalf("second: %v", evs[1])
	}
	for _, ev := range evs {
		raw := leakScanJSON(t, ev, "table_id")
		if strings.Contains(raw, "Window") || strings.Contains(raw, "4321") {
			t.Fatalf("table label leaked: %s", raw)
		}
	}
}

// --- ut-docs#2234: periodic held-order re-affirm churn ---------------------
//
// The ~30s held-order re-affirm tick (sync_admin.go's
// heldOrderClaimReaffirmTick -> reaffirmHeldOrderTableClaims) re-claims
// every parked order's table whether or not anything changed, which used to
// put a byte-identical table_assignment into the stream roughly twice a
// minute per parked order. ADR-0092's Amendment (2026-09-20) narrows ONLY
// that path: an unchanged outcome for the same table within the same
// diagnostic session is not re-emitted. Everything an operator does still
// emits unconditionally.

// letAnotherLiveTillHold hands tableID to a DIFFERENT, still-live till, so
// this till's next claim is genuinely refused (a plain re-claim of a table
// this till already holds is a refresh that still reports claimed, the
// own-empty-till-id row disjunct of ut-docs#1704).
func letAnotherLiveTillHold(t *testing.T, dp *common.Deps, repo *data.POSRepo, tableID string) {
	t.Helper()
	if err := repo.ReleaseTableClaim(context.Background(), tableID); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO tills (id, name, bearer_hash, last_seen_at) VALUES ('till-other', 'Other', 'bh-o', ?)`,
		time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if claimed, err := repo.ClaimTableForTill(context.Background(), tableID, "till-other", time.Now().Add(-time.Hour)); err != nil || !claimed {
		t.Fatalf("other till's claim: claimed=%v err=%v", claimed, err)
	}
}

// Two ticks, same table, same session, identical outcome: one event, not two.
func TestPeriodicReaffirmSuppressesUnchangedTableAssignment(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-same", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "T1")
	for i := 0; i < 2; i++ {
		if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
			t.Fatalf("tick %d: claimed=%v err=%v", i, claimed, err)
		}
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 1 {
		t.Fatalf("table_assignment events = %d, want 1 (the second tick is unchanged churn)", len(evs))
	}
	if evs[0]["table_id"] != tableID || evs[0]["outcome"] != diagnostics.TableOutcomeClaimed {
		t.Fatalf("event = %v", evs[0])
	}
	// The claim itself is never gated — only the diagnostic side effect is.
	if !tableOccupied(t, dp, tableID) {
		t.Fatal("the suppressed tick must still have done the claim work")
	}
}

// The first observation of a table within a session always emits — there is
// no prior cache entry to compare against.
func TestPeriodicReaffirmFirstObservationEmits(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-first", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "T1")
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
		t.Fatalf("first tick: claimed=%v err=%v", claimed, err)
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 1 || evs[0]["outcome"] != diagnostics.TableOutcomeClaimed {
		t.Fatalf("events = %v, want one claimed", evs)
	}
}

// A genuine change between ticks is exactly what the stream exists to show:
// claimed on tick 1, refused on tick 2 (another live till took the table)
// emits BOTH.
func TestPeriodicReaffirmEmitsWhenOutcomeChanges(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-change", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "T1")
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
		t.Fatalf("tick 1: claimed=%v err=%v", claimed, err)
	}
	letAnotherLiveTillHold(t, dp, repo, tableID)
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || claimed {
		t.Fatalf("tick 2: claimed=%v err=%v, want refused", claimed, err)
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 2 {
		t.Fatalf("table_assignment events = %d, want 2 (the outcome changed)", len(evs))
	}
	if evs[0]["outcome"] != diagnostics.TableOutcomeClaimed || evs[1]["outcome"] != diagnostics.TableOutcomeRefused {
		t.Fatalf("outcomes = %v / %v", evs[0]["outcome"], evs[1]["outcome"])
	}
}

// A fresh diagnostic session must never be silently gapped by what the
// PREVIOUS session already saw: the cache is scoped by session id, so the
// new session's first re-affirm of the same table with the same outcome
// still emits.
func TestPeriodicReaffirmEmitsAgainInNewDiagnosticSession(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-old", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "T1")
	for i := 0; i < 2; i++ {
		if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
			t.Fatalf("old session tick %d: claimed=%v err=%v", i, claimed, err)
		}
	}
	if evs := ringEventsOfType(t, "table_assignment"); len(evs) != 1 {
		t.Fatalf("old session: events = %d, want 1", len(evs))
	}
	// A new session starts (Activate resets the ring), same table, same
	// outcome as the old session's last emit.
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-new", time.Now()); err != nil {
		t.Fatal(err)
	}
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
		t.Fatalf("new session tick: claimed=%v err=%v", claimed, err)
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 1 || evs[0]["table_id"] != tableID {
		t.Fatalf("new session: events = %v, want the same table re-emitted once", evs)
	}
}

// The invariant that must never regress: an operator-driven claim
// (periodic=false, i.e. pos_api.go / hold_api.go) ALWAYS emits, even twice
// in a row with an identical outcome. Deduplicating those would be a real
// diagnostics bug, not an optimization.
func TestOperatorDrivenClaimAlwaysEmitsEvenWhenUnchanged(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-operator-claim", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "T1")
	for i := 0; i < 2; i++ {
		if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, false); err != nil || !claimed {
			t.Fatalf("operator claim %d: claimed=%v err=%v", i, claimed, err)
		}
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 2 {
		t.Fatalf("table_assignment events = %d, want 2 — an operator-driven claim is never deduplicated", len(evs))
	}
}

// Per-table state: one table's cache entry must never suppress another
// table's first emit in the same pass.
func TestPeriodicReaffirmDedupIsPerTable(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-multi", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableA := createTestTable(t, dp, "T1")
	tableB := createTestTable(t, dp, "T2")
	for _, id := range []string{tableA, tableA, tableB} {
		if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, id, true); err != nil || !claimed {
			t.Fatalf("periodic claim of %s: claimed=%v err=%v", id, claimed, err)
		}
	}
	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 2 {
		t.Fatalf("table_assignment events = %d, want 2 (A once, B once)", len(evs))
	}
	if evs[0]["table_id"] != tableA || evs[1]["table_id"] != tableB {
		t.Fatalf("events = %v, want table A then table B", evs)
	}
}

// A claim that stays "claimed" while via flips primary<->local is a real
// primary-reachability transition, not churn — the dedup key includes via
// specifically so a failover between ticks is never silently swallowed.
func TestPeriodicReaffirmEmitsWhenViaChanges(t *testing.T) {
	withDiagnosticsTestState(t)
	_, dp := newPOSTestDeps(t)
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-periodic-via", time.Now()); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPOSRepo(dp.Db)
	tableID := createTestTable(t, dp, "T1")

	primary := newClaimProxyPrimary(t, true)
	setReplicaSettings(t, dp.Settings, primary.srv.URL, "b-123")
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
		t.Fatalf("tick 1 (primary reachable): claimed=%v err=%v", claimed, err)
	}

	primary.srv.Close() // primary goes unreachable between ticks
	if claimed, err := claimTableWriteThrough(context.Background(), dp, repo, tableID, true); err != nil || !claimed {
		t.Fatalf("tick 2 (primary unreachable, local fallback): claimed=%v err=%v", claimed, err)
	}

	evs := ringEventsOfType(t, "table_assignment")
	if len(evs) != 2 {
		t.Fatalf("table_assignment events = %d, want 2 (outcome unchanged but via flipped primary->local)", len(evs))
	}
	if evs[0]["outcome"] != diagnostics.TableOutcomeClaimed || evs[1]["outcome"] != diagnostics.TableOutcomeClaimed {
		t.Fatalf("both ticks must report claimed: %v / %v", evs[0]["outcome"], evs[1]["outcome"])
	}
	if evs[0]["via"] != diagnostics.ViaPrimary || evs[1]["via"] != diagnostics.ViaLocal {
		t.Fatalf("via = %v / %v, want primary then local", evs[0]["via"], evs[1]["via"])
	}
}

// Order-status wiring: the one-tap status POST emits the change with the
// receipt number and the closed status value.
func TestOrderStatusPostEmitsOrderStatus(t *testing.T) {
	withDiagnosticsTestState(t)
	mux, dp, dbase := newOrderStatusTestDeps(t)
	seedOrderStatusTestSale(t, dbase, "sale-1", "R-0001")
	if err := diagnostics.Activate(t.Context(), dp.Settings, "sess-order", time.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := postOrderStatus(mux, "R-0001", "preparing"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	evs := ringEventsOfType(t, "order_status")
	if len(evs) != 1 || evs[0]["order_id"] != "R-0001" || evs[0]["status"] != "preparing" || evs[0]["applied"] != true || evs[0]["via"] != diagnostics.ViaLocal {
		t.Fatalf("events = %v", evs)
	}
}

// Tax-provenance wiring: folding a catalog-suggested takeaway rate into an
// active override emits one transition per tax code that actually changed.
func TestMergeTakeawayOverridesEmitsTaxProvenance(t *testing.T) {
	withDiagnosticsTestState(t)
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	// The plugin row the setting hangs off (FK) — same real PersistManifest
	// path TestReconcileTaxDeTakeawayOverridesOnActivate_Unit uses.
	seedInstalledPlugin(t, db, taxDePluginID, "1.0.0")
	seedRateAskHook(t, db, taxDePluginID)
	if err := diagnostics.Activate(t.Context(), data.NewSettingsRepo(db), "sess-prov", time.Now()); err != nil {
		t.Fatal(err)
	}
	if added, failed := mergeTakeawayOverrides(context.Background(), db, map[string]int{"tax_std": 700}); failed || added != 1 {
		t.Fatalf("merge: added=%d failed=%v", added, failed)
	}
	// Same key again: add-only, nothing changes, nothing emitted.
	if added, failed := mergeTakeawayOverrides(context.Background(), db, map[string]int{"tax_std": 1900}); failed || added != 0 {
		t.Fatalf("re-merge: added=%d failed=%v", added, failed)
	}
	evs := ringEventsOfType(t, "tax_provenance")
	if len(evs) != 1 || evs[0]["tax_code_id"] != "tax_std" || evs[0]["from"] != diagnostics.ProvenanceCatalogSuggestion || evs[0]["to"] != diagnostics.ProvenanceActiveOverride {
		t.Fatalf("events = %v", evs)
	}
}

// A till with no log file (Android/iOS) must not show a dead end: the card
// renders the recent-events ring with a Copy button, and the ring holds no
// message text (only level, component and a short problem type).
func TestSettingsPage_NoLogFileShowsRecentEventsNotADeadEnd(t *testing.T) {
	mux, _ := newDiagnosticsDeps(t, "http://127.0.0.1:1")
	logging.DetachFile()
	logging.ResetRing()
	logging.L().Warnf("cloudsync: push for Flat White 3.20 failed: timeout")
	html := getAs(mux, "/settings", &mgrUser).Body.String()
	for _, want := range []string{`data-testid="diagnostics-ring"`, `data-testid="diagnostics-copy-ring"`, "WARN cloudsync timeout"} {
		if !strings.Contains(html, want) {
			t.Errorf("card lacks %q", want)
		}
	}
	if strings.Contains(html, "Flat White") || strings.Contains(html, "3.20") {
		t.Error("recent events leak message text")
	}
	logging.ResetRing()
	html = getAs(mux, "/settings", &mgrUser).Body.String()
	if !strings.Contains(html, `data-testid="diagnostics-ring-empty"`) {
		t.Error("empty ring shows no explanation")
	}
}
