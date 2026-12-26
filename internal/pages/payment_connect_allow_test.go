package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// The in-place "Allow" card (ADR-0198 3.1 keeps the explicit, audited manager
// grant; this only puts it where the manager is): a payment plugin that
// declared net:payment_broker and does not hold it yet is named on Card
// readers and on its own setup page, with one button.

const allowRoute = "/settings/card-readers/allow-connect"

// seedBrokerAsk declares net:payment_broker for pluginID with the given grant.
func seedBrokerAsk(t *testing.T, dp *common.Deps, pluginID string, granted int) {
	t.Helper()
	if _, err := dp.Db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES (?, ?, ?, ?)`,
		"pb-"+pluginID, pluginID, plugins.BrokerNetPermission, granted); err != nil {
		t.Fatal(err)
	}
}

func brokerGranted(t *testing.T, dp *common.Deps, pluginID string) bool {
	t.Helper()
	g, _, err := data.NewPluginRepo(dp.Db).CheckPermission(t.Context(), pluginID, plugins.BrokerNetPermission)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func cardReadersPage(t *testing.T, mux *http.ServeMux, user auth.User) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/settings/card-readers", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(req, user))
	if rec.Code != http.StatusOK {
		t.Fatalf("page = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func postAllow(mux *http.ServeMux, user auth.User, form url.Values, htmx bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, allowRoute, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(req, user))
	return rec
}

func TestConnectAllow_CardReadersPageNamesThePluginAboveEverything(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	seedReaderPlugin(t, dp, "p.demo", "demopay", true) // a payment entry with a connect block
	seedBrokerAsk(t, dp, "p.demo", 0)

	body := cardReadersPage(t, mux, mgr)
	card := strings.Index(body, `data-testid="payment-connect-allow"`)
	if card < 0 {
		t.Fatalf("no Allow card for a payment plugin without net:payment_broker:\n%s", body)
	}
	if !strings.Contains(body, "Pay demopay needs your permission to connect to the card payment service") {
		t.Errorf("the card must name the plugin in plain words:\n%s", body)
	}
	if !strings.Contains(body, `hx-post="`+allowRoute+`"`) || !strings.Contains(body, `name="plugin_id" value="p.demo"`) {
		t.Errorf("the card must carry one Allow button posting the plugin id:\n%s", body)
	}
	for _, later := range []string{"/ui/slot/payments.providers", `id="card-readers-card"`} {
		if i := strings.Index(body, later); i < 0 || i < card {
			t.Errorf("the Allow card must come before %s (card=%d, it=%d)", later, card, i)
		}
	}

	// Granted: no card.
	if err := plugins.GrantPermission(t.Context(), dp.Db, "p.demo", plugins.BrokerNetPermission); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(cardReadersPage(t, mux, mgr), `data-testid="payment-connect-allow"`) {
		t.Error("a granted plugin must not be asked again")
	}
}

func TestConnectAllow_NotOfferedWhereItCannotWork(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	seedBrokerAsk(t, dp, "p.demo", 0)
	// A plugin that never declared the permission is not asked for it.
	seedReaderPlugin(t, dp, "p.plain", "plainpay", true)
	if body := cardReadersPage(t, mux, mgr); strings.Contains(body, "Pay plainpay needs") {
		t.Error("a plugin that does not declare net:payment_broker must not get a card")
	}

	// The reader app keeps today's behaviour (ADR-0235).
	func() {
		defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
		if strings.Contains(cardReadersPage(t, mux, mgr), `data-testid="payment-connect-allow"`) {
			t.Error("the reader app must not offer the in-place grant")
		}
		if rec := postAllow(mux, mgr, url.Values{"plugin_id": {"p.demo"}, "override_pin": {dataAPITestManagerPIN}}, true); brokerGranted(t, dp, "p.demo") {
			t.Errorf("the reader app must refuse the grant (%d)", rec.Code)
		}
	}()

	// An additional till never holds the connection.
	_ = dp.Settings.Set(t.Context(), "sync.primary_url", "http://main.local:8080")
	_ = dp.Settings.Set(t.Context(), tillRoleSettingsKey, data.TillRoleSatellite)
	if strings.Contains(cardReadersPage(t, mux, mgr), `data-testid="payment-connect-allow"`) {
		t.Error("an additional till must not offer the in-place grant")
	}
	if rec := postAllow(mux, mgr, url.Values{"plugin_id": {"p.demo"}, "override_pin": {dataAPITestManagerPIN}}, true); brokerGranted(t, dp, "p.demo") {
		t.Errorf("an additional till must refuse the grant (%d)", rec.Code)
	}
}

func TestConnectAllow_GrantNeedsTheManagerPINAndIsAudited(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	seedBrokerAsk(t, dp, "p.demo", 0)

	// No PIN: core's PIN dialog, nothing granted.
	rec := postAllow(mux, mgr, url.Values{"plugin_id": {"p.demo"}}, true)
	if rec.Header().Get("X-UT-Response") != "elevation-prompt" || brokerGranted(t, dp, "p.demo") {
		t.Fatalf("without a PIN: want the PIN dialog and no grant (%d, granted=%v)", rec.Code, brokerGranted(t, dp, "p.demo"))
	}
	if !strings.Contains(rec.Body.String(), `name="plugin_id"`) || !strings.Contains(rec.Body.String(), "Pay demopay") {
		t.Errorf("the dialog must replay the plugin id and say what is approved:\n%s", rec.Body.String())
	}
	// Wrong PIN: still nothing.
	rec = postAllow(mux, mgr, url.Values{"plugin_id": {"p.demo"}, "override_pin": {"000001"}}, true)
	if rec.Header().Get("X-UT-Response") != "elevation-prompt" || brokerGranted(t, dp, "p.demo") {
		t.Fatalf("wrong PIN must not grant (%d)", rec.Code)
	}
	// A cashier session cannot use the route at all, even with a manager's PIN.
	rec = postAllow(mux, auth.User{ID: "cashier-1", Role: "cashier"}, url.Values{"plugin_id": {"p.demo"}, "override_pin": {dataAPITestManagerPIN}}, true)
	if brokerGranted(t, dp, "p.demo") {
		t.Fatalf("a cashier session must not grant (%d)", rec.Code)
	}

	// The manager's PIN: granted, audited, the page reloads.
	rec = postAllow(mux, mgr, url.Values{"plugin_id": {"p.demo"}, "override_pin": {dataAPITestManagerPIN}}, true)
	if rec.Code != http.StatusOK || !brokerGranted(t, dp, "p.demo") {
		t.Fatalf("manager PIN: %d granted=%v: %s", rec.Code, brokerGranted(t, dp, "p.demo"), rec.Body.String())
	}
	if rec.Header().Get("HX-Refresh") != "true" {
		t.Errorf("the page must reload so the pairing card appears (HX-Refresh=%q)", rec.Header().Get("HX-Refresh"))
	}
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'payment_connect.permission_granted' AND entity_id = 'p.demo' AND actor_id = ?`, mgr.ID).Scan(&n); err != nil || n != 1 {
		t.Errorf("want one audit row of the grant by the approver, got %d (%v)", n, err)
	}
	// Only the broker permission: no other grant rides along.
	seedReaderPlugin(t, dp, "p.two", "twopay", true)
	if _, err := dp.Db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('x1','p.two','device:tap_to_pay',0)`); err != nil {
		t.Fatal(err)
	}
	seedBrokerAsk(t, dp, "p.two", 0)
	postAllow(mux, mgr, url.Values{"plugin_id": {"p.two"}, "override_pin": {dataAPITestManagerPIN}}, true)
	if g, _, _ := data.NewPluginRepo(dp.Db).CheckPermission(t.Context(), "p.two", plugins.TapDevicePermission); g || !brokerGranted(t, dp, "p.two") {
		t.Errorf("the in-place grant is net:payment_broker only (tap granted=%v)", g)
	}
}

func TestConnectAllow_RefusesAPluginThatIsNotAsking(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	// Declares the permission, but is no payment plugin: no entry, no card.
	seedReaderPlugin(t, dp, "p.x", "xpay", true)
	if _, err := dp.Db.Exec(`UPDATE plugin_entries SET config_json = '' WHERE plugin_id = 'p.x'`); err != nil {
		t.Fatal(err)
	}
	seedBrokerAsk(t, dp, "p.x", 0)
	for _, id := range []string{"p.x", "p.nope", ""} {
		rec := postAllow(mux, mgr, url.Values{"plugin_id": {id}, "override_pin": {dataAPITestManagerPIN}}, true)
		if rec.Code == http.StatusOK || rec.Header().Get("HX-Refresh") != "" {
			t.Errorf("plugin %q: want a refusal, got %d", id, rec.Code)
		}
	}
	if brokerGranted(t, dp, "p.x") {
		t.Error("the route is not a generic grant surface")
	}
}

// A provider whose credential stays in the cloud (connect.custody "relay") is
// paired from its card: typing a reader id for it can never work, so the
// hand-typed form does not offer it and the POST refuses it.
func TestCardReaders_RelayProviderIsNotInTheTypedForm(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	seedReaderPlugin(t, dp, "p.relay", "relaypay", true)
	if _, err := dp.Db.Exec(`UPDATE plugin_entries SET config_json = '{"connect":{"source_setting":"credential_source","custody":"relay"}}' WHERE plugin_id = 'p.relay' AND type = 'payment'`); err != nil {
		t.Fatal(err)
	}
	// Find readers, above the typed form, may offer both.
	_, body, _ := strings.Cut(cardReadersPage(t, mux, mgr), `data-testid="card-reader-typed"`)
	if !strings.Contains(body, `<option value="demopay">`) {
		t.Fatalf("a typed-id provider must stay in the list:\n%s", body)
	}
	if strings.Contains(body, `<option value="relaypay">`) {
		t.Error("a relay provider must not be offered in the hand-typed Provider list")
	}
	rec := postReaderForm(t, mux, allowRoute[:len("/settings/card-readers")], "manager", url.Values{"name": {"X"}, "method_key": {"relaypay"}, "reader_ref": {"tmr_1"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("typed add for a relay provider = %d, want 422", rec.Code)
	}
	if rows, _ := data.NewCardReaderRepo(dp.Db).ListActive(t.Context()); len(rows) != 0 {
		t.Errorf("no reader may be stored: %+v", rows)
	}
}

// The pairing cards come first under their own heading; the hand-typed form
// sits below, folded away.
func TestCardReaders_PairingCardsFirstTypedFormFolded(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	// No plugin fills the slot: no heading over nothing.
	if strings.Contains(cardReadersPage(t, mux, mgr), "Connect your card machine") {
		t.Error("the heading must not stand over an empty slot")
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,config_json,is_active) VALUES
		('pc1','p.demo','page','setup','/plugin/p.demo/setup','Demo setup','{"view":"p.demo.setup","content_slot":"payments.providers"}',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_permissions(id,plugin_id,permission,granted) VALUES('pc1p','p.demo','ui:slot:payments.providers',1)`); err != nil {
		t.Fatal(err)
	}
	body := cardReadersPage(t, mux, mgr)
	head, slot, typed := strings.Index(body, "Connect your card machine"), strings.Index(body, "/ui/slot/payments.providers"), strings.Index(body, `data-testid="card-reader-typed"`)
	if head < 0 || slot < head || typed < slot {
		t.Fatalf("want heading < slot < typed form, got %d %d %d:\n%s", head, slot, typed, body)
	}
	form := strings.Index(body, `id="card-reader-add-form"`)
	if !strings.Contains(body, `<details class="card-reader-typed" data-testid="card-reader-typed">`) || form < typed {
		t.Errorf("the typed form must sit inside a closed <details> (typed=%d form=%d)", typed, form)
	}
	if !strings.Contains(body, "Add a reader by its ID") {
		t.Error("the folded form needs its plain-words toggle")
	}
}

// The plugin's own setup page (its menu tile) shows the same Allow card.
func TestConnectAllow_PluginSetupPageShowsTheCard(t *testing.T) {
	h := providersHarness(t)
	registerCardReaderSettings(h.mux, h.d)
	h.answerWith(`{"document":{"version":1,"components":[]}}`)
	seedBrokerAsk(t, h.d, viewPluginID, 0)
	rec := h.do(http.MethodGet, "/plugin/views/setup", nil, false)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-testid="payment-connect-allow"`) || !strings.Contains(body, "Views needs your permission") {
		t.Fatalf("the setup page must show the Allow card (%d):\n%s", rec.Code, body)
	}
	if i, j := strings.Index(body, `data-testid="payment-connect-allow"`), strings.Index(body, `id="plugin-view"`); j < i {
		t.Errorf("the card must sit above the plugin's view (%d, %d)", i, j)
	}
	// Another plugin's page never shows it.
	if rec := h.do(http.MethodGet, "/plugin/other/setup", nil, false); strings.Contains(rec.Body.String(), `data-testid="payment-connect-allow"`) {
		t.Error("only the asking plugin's page shows the card")
	}
}

// Why the live till drew no pairing card: the slot WAS offered (a standalone
// till), but the plugin answered an empty document (its connect call was
// refused without the grant) and an empty document hides the card, so the page
// showed nothing of the plugin. The Allow card now stands in that gap.
func TestProvidersSlot_UngrantedPluginAnswersEmptyAndTheAllowCardStandsIn(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	seedBrokerAsk(t, dp, "p.demo", 0)
	if !providersSlotAvailable(t.Context(), dp) {
		t.Fatal("a standalone till must offer the slot")
	}
	body := cardReadersPage(t, mux, mgr)
	if !strings.Contains(body, "/ui/slot/payments.providers") || !strings.Contains(body, `data-testid="payment-connect-allow"`) {
		t.Fatalf("the page must load the slot AND show the Allow card:\n%s", body)
	}
	h := providersHarness(t)
	h.answerWith(`{"document":{"version":1,"components":[]}}`)
	h.otherWith(`{"document":{"version":1,"components":[]}}`, 0)
	if out := strings.TrimSpace(h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true).Body.String()); out != "" {
		t.Fatalf("an empty document draws no card: %q", out)
	}
}

// A card that asks the owner to do something (a primary button, or a step in
// progress) is drawn open, so "Pair a machine" is on screen; a card with
// nothing to do (paired: only a danger button) stays folded.
func TestProvidersSlot_CardThatNeedsAnActionIsOpen(t *testing.T) {
	h := providersHarness(t)
	h.answerWith(`{"document":{"version":1,"components":[
		{"type":"text","text":{"literal":"No machine is paired."}},
		{"type":"button","action":"start","style":"primary","label":{"literal":"Pair a machine"}}]}}`)
	h.otherWith(`{"document":{"version":1,"components":[
		{"type":"text","text":{"literal":"Paired."}},
		{"type":"button","action":"disconnect","style":"danger","label":{"literal":"Unpair"}}]}}`, 0)
	body := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true).Body.String()
	if strings.Count(body, `<details class="plugin-slot-collapsed" open>`) != 1 || strings.Count(body, `<details class="plugin-slot-collapsed">`) != 1 {
		t.Fatalf("want the unpaired card open and the paired card folded:\n%s", body)
	}
	open := body[strings.Index(body, `<details class="plugin-slot-collapsed" open>`):]
	if end := strings.Index(open, "</details>"); end < 0 || !strings.Contains(open[:end], "Pair a machine") {
		t.Errorf("the open card must be the one with the primary button:\n%s", body)
	}
	// A step in progress (the document refreshes every few seconds) stays open after a reload.
	h.answerWith(`{"document":{"version":1,"refresh":{"every_s":3},"components":[
		{"type":"text","text":{"literal":"Type the code on the machine."}},
		{"type":"button","action":"cancel","style":"secondary","label":{"literal":"Cancel"}}]}}`)
	if body := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true).Body.String(); strings.Count(body, `<details class="plugin-slot-collapsed" open>`) != 1 {
		t.Errorf("a step in progress must be drawn open:\n%s", body)
	}
}

// seedRelayProvider is a payment plugin whose machine is paired through the
// cloud (custody relay), with the readers hook; connected sets its source.
func seedRelayProvider(t *testing.T, dp *common.Deps, connected bool) *readerPlugin {
	t.Helper()
	rp := seedReaderPlugin(t, dp, "p.relay", "relaypay", true)
	if _, err := dp.Db.Exec(`UPDATE plugin_entries SET config_json = '{"connect":{"source_setting":"credential_source","custody":"relay"}}' WHERE plugin_id = 'p.relay' AND type = 'payment'`); err != nil {
		t.Fatal(err)
	}
	if connected {
		if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(t.Context(), "p.relay", "credential_source", `"app"`, "global", false); err != nil {
			t.Fatal(err)
		}
	}
	wireProviderCustody(dp)
	t.Cleanup(func() { paybroker.SetCustodySource(nil); paybroker.SetRelayRefundSource(nil) })
	resetConnectedAutoAdd()
	t.Cleanup(resetConnectedAutoAdd)
	return rp
}

func listOf(ids ...string) func(map[string]any) (json.RawMessage, error) {
	return func(map[string]any) (json.RawMessage, error) {
		var rows []string
		for _, id := range ids {
			rows = append(rows, `{"reader_id":"`+id+`","label":"Front counter","state":"unknown"}`)
		}
		return json.RawMessage(`{"readers":[` + strings.Join(rows, ",") + `]}`), nil
	}
}

// Owner 2026-12-23: a paired machine must take a payment with no extra step.
// Once a cloud-paired provider is connected and this till has no reader for it,
// opening Card readers adds its one machine (the pairing already chose it).
func TestCardReaders_PairedMachineBecomesAReaderWithNoExtraStep(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	rp := seedRelayProvider(t, dp, true)
	rp.readersAnswer = listOf("tr_abc12345")

	body := cardReadersPage(t, mux, mgr)
	rows, err := data.NewCardReaderRepo(dp.Db).ListActiveByMethod(t.Context(), "relaypay")
	if err != nil || len(rows) != 1 || rows[0].ReaderRef != "tr_abc12345" || rows[0].Name != "Front counter" {
		t.Fatalf("the paired machine must be a reader now: %+v (%v)", rows, err)
	}
	if !strings.Contains(body, "Front counter") {
		t.Errorf("the page must list it:\n%s", body)
	}
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'card_reader_added' AND entity_id = ?`, rows[0].ID).Scan(&n); err != nil || n != 1 {
		t.Errorf("the add must be audited once, got %d (%v)", n, err)
	}
	// Idempotent, and no provider call once the till has its reader.
	calls := len(rp.readerCalls())
	cardReadersPage(t, mux, mgr)
	if got, _ := data.NewCardReaderRepo(dp.Db).ListActiveByMethod(t.Context(), "relaypay"); len(got) != 1 || len(rp.readerCalls()) != calls {
		t.Errorf("a second open must add nothing and ask nothing (rows=%d calls %d->%d)", len(got), calls, len(rp.readerCalls()))
	}
	// A reader the manager removed is not brought back.
	if _, err := data.NewCardReaderRepo(dp.Db).SoftRemove(t.Context(), rows[0].ID); err != nil {
		t.Fatal(err)
	}
	resetConnectedAutoAdd()
	cardReadersPage(t, mux, mgr)
	if got, _ := data.NewCardReaderRepo(dp.Db).ListActiveByMethod(t.Context(), "relaypay"); len(got) != 0 {
		t.Errorf("a removed reader must stay removed: %+v", got)
	}
}

func TestCardReaders_NoAutoAddWhenNotConnectedOrSeveralMachines(t *testing.T) {
	mux, dp := authRig(t)
	mgr := auth.User{ID: seedDataAPIManager(t, dp.Db), Role: "manager"}
	rp := seedRelayProvider(t, dp, false)
	rp.readersAnswer = listOf("tr_abc12345")
	cardReadersPage(t, mux, mgr)
	if got, _ := data.NewCardReaderRepo(dp.Db).ListActive(t.Context()); len(got) != 0 || len(rp.readerCalls()) != 0 {
		t.Fatalf("not connected: nothing asked, nothing added (rows=%d calls=%d)", len(got), len(rp.readerCalls()))
	}
	if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(t.Context(), "p.relay", "credential_source", `"app"`, "global", false); err != nil {
		t.Fatal(err)
	}
	rp.readersAnswer = listOf("tr_abc12345", "tr_def67890")
	cardReadersPage(t, mux, mgr)
	if got, _ := data.NewCardReaderRepo(dp.Db).ListActive(t.Context()); len(got) != 0 {
		t.Errorf("several machines: the manager picks (Find readers), none is added: %+v", got)
	}
	// Asked once, then left alone for a while (no provider call per page open).
	calls := len(rp.readerCalls())
	cardReadersPage(t, mux, mgr)
	if len(rp.readerCalls()) != calls {
		t.Errorf("a second open right after must not ask again (%d -> %d)", calls, len(rp.readerCalls()))
	}
	// A cashier never triggers it.
	resetConnectedAutoAdd()
	rp.readersAnswer = listOf("tr_abc12345")
	req := httptest.NewRequest(http.MethodGet, "/settings/card-readers", nil)
	mux.ServeHTTP(httptest.NewRecorder(), auth.WithUser(req, auth.User{ID: "cashier-1", Role: "cashier"}))
	if got, _ := data.NewCardReaderRepo(dp.Db).ListActive(t.Context()); len(got) != 0 {
		t.Errorf("a cashier must not add a reader: %+v", got)
	}
}

// A plugin's "no machine is bound to this sale" decline tells the cashier
// where to fix it, never a generic decline.
func TestTenderDeclineKey_ReaderNotBoundPointsAtCardReaders(t *testing.T) {
	chdirRoot(t)
	err := &plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(`{"decline_code":"reader_not_bound"}`)}
	key := tenderDeclineKey(err)
	if key != "pos.toast.payment_declined_reader_not_bound" {
		t.Fatalf("key = %q", key)
	}
	raw, _ := os.ReadFile("web/locales/en.json")
	var en map[string]string
	if json.Unmarshal(raw, &en) != nil || !strings.Contains(en[key], "No card machine is chosen for this till") || !strings.Contains(en[key], "Card readers") {
		t.Errorf("en text = %q", en[key])
	}
}

// A panel's own redraw (a step in progress asked to be refreshed) is not cut
// off at the slot's short first-draw bound: it blocks no page, and a plugin
// that looks something up while a code is open needs the time. A paging link
// keeps the slot's bound (ut-docs#4114).
func TestProvidersSlot_PanelRefreshGetsAPagesBoundNotTheSlots(t *testing.T) {
	h := providersHarness(t)
	shortenSlotTimeout(t, 100*time.Millisecond)
	h.answerWith(slotDoc("VIEWS"))
	h.otherWith(`{"document":{"version":1,"refresh":{"every_s":3},"components":[{"type":"text","text":{"literal":"Waiting for the card machine"}}]}}`, 300*time.Millisecond)
	panel := pluginSlotEntryPanelID("payments.providers", data.PageEntryRow{PluginID: slotOtherID, EntryKey: "setup"})
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", panel)
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("/plugin/other/setup?slot=payments.providers&_refresh=1&_seen=x"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Waiting for the card machine") {
		t.Fatalf("a slow refresh must still draw (%d): %s", rec.Code, rec.Body.String())
	}
	if rec := get("/plugin/other/setup?slot=payments.providers"); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "Waiting for the card machine") {
		t.Errorf("a paging GET keeps the slot's short bound (%d)", rec.Code)
	}
}

// resetConnectedAutoAdd forgets the retry marks between tests.
func resetConnectedAutoAdd() {
	connectedAddTried.mu.Lock()
	defer connectedAddTried.mu.Unlock()
	connectedAddTried.at = map[string]time.Time{}
}
