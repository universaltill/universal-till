package pages

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
)

// G3 approve:"manager" (manager PIN before a plugin action) and G2 refresh
// (ADR-0121 s7 amendment, 2026-12-15).

const approveDoc = `{"document":{"version":1,"title":{"literal":"Setup"},"components":[
	{"type":"text","text":{"literal":"state A"}},
	{"type":"button","action":"start","label":{"literal":"Connect"},"approve":"manager",
	 "approve_summary":{"literal":"Start connecting the account."},
	 "approve_context":[{"literal":"Cafe <Nord>"},{"literal":"ending 1234"}]},
	{"type":"button","action":"cancel","label":{"literal":"Cancel"}}]}}`

const plainDoc = `{"document":{"version":1,"components":[
	{"type":"button","action":"start","label":{"literal":"Connect"}}]}}`

const refreshDoc = `{"document":{"version":1,"refresh":{"every_s":5},"components":[
	{"type":"text","text":{"literal":"waiting"}}]}}`

type approveRig struct {
	*slotHarness
	mgr   string
	panel string
	mu    sync.Mutex
	asks  []map[string]any // ui.action.ask payloads
	viewD string           // what ui.view.ask answers
	actD  string           // what ui.action.ask answers
}

func newApproveRig(t *testing.T) *approveRig {
	t.Helper()
	h := providersHarness(t)
	t.Setenv("UT_AUTH", "on")
	h.d.AuthSvc = auth.NewService(h.d.Db)
	h.d.Settings = settings.NewStore(h.d.Db)
	r := &approveRig{slotHarness: h, mgr: seedDataAPIManager(t, h.d.Db), viewD: approveDoc, actD: approveDoc}
	r.panel = pluginSlotEntryPanelID("payments.providers", data.PageEntryRow{PluginID: viewPluginID, EntryKey: "setup"})
	h.mu.Lock()
	h.answer = func(ev plugins.Event) (json.RawMessage, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if ev.Type == pluginActionAskEvent {
			var p map[string]any
			_ = json.Unmarshal(ev.Payload, &p)
			r.asks = append(r.asks, p)
			return json.RawMessage(r.actD), nil
		}
		return json.RawMessage(r.viewD), nil
	}
	h.mu.Unlock()
	h.otherWith(`{"document":{"version":1,"components":[]}}`, 0)
	return r
}

func (r *approveRig) askCount() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.asks) }

func (r *approveRig) as(user auth.User, method, path string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	r.t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req.Header.Set("HX-Request", "true")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, auth.WithUser(req, user))
	return rec
}

func (r *approveRig) manager() auth.User { return auth.User{ID: r.mgr, Role: "manager"} }

// draw loads the slot once, as the Card readers page does: core now knows
// which actions of the entry ask a PIN.
func (r *approveRig) draw() *httptest.ResponseRecorder {
	return r.as(r.manager(), http.MethodGet, "/ui/slot/payments.providers", nil, nil)
}

func (r *approveRig) post(action, pin string, extra url.Values) *httptest.ResponseRecorder {
	f := url.Values{"_action": {action}}
	if pin != "" {
		f.Set("override_pin", pin)
	}
	for k, v := range extra {
		f[k] = v
	}
	return r.as(r.manager(), http.MethodPost, "/plugin/views/setup", f, map[string]string{"HX-Target": r.panel})
}

func TestApprove_NoPINMeansThePluginIsNotAskedAndTheDialogShowsWhatIsApproved(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	rec := r.post("start", "", nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("X-UT-Response") != "elevation-prompt" || !strings.Contains(body, `id="elevation-modal"`) {
		t.Fatalf("want the PIN dialog: %d %v\n%s", rec.Code, rec.Header(), body)
	}
	if r.askCount() != 0 {
		t.Fatalf("the plugin was asked %d times without a PIN", r.askCount())
	}
	for _, want := range []string{
		"Start connecting the account.",
		`<bdi class="elevation-context-name" title="Cafe &lt;Nord&gt;">Cafe &lt;Nord&gt;</bdi>`,
		"ending 1234",
		`name="_action" value="start"`,
		`name="_pt" value="` + r.panel + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dialog lacks %q:\n%s", want, body)
		}
	}
	// The dialog answers into its own message box, never over the panel.
	if !strings.Contains(body, `hx-target="#`+r.panel+`-alert"`) || strings.Contains(body, `hx-target="#`+r.panel+`"`) {
		t.Errorf("the dialog must target the panel's own message box:\n%s", body)
	}
	if !strings.Contains(body, `hx-post="/plugin/views/setup"`) {
		t.Errorf("the dialog re-posts to the entry's route:\n%s", body)
	}
}

func TestApprove_WrongPINChangesNothingAndAsksAgain(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	rec := r.post("start", "111111", nil)
	if rec.Header().Get("X-UT-Response") != "elevation-prompt" || !strings.Contains(rec.Body.String(), "elevation.error_invalid_pin") && !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Fatalf("a wrong PIN must re-prompt with an error: %d\n%s", rec.Code, rec.Body.String())
	}
	if r.askCount() != 0 {
		t.Fatalf("asked %d times", r.askCount())
	}
}

func TestApprove_RightPINAsksThePluginWithTheApproverAndNeverForwardsThePIN(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	// The retry arrives from the dialog: its own message box is the HX-Target, the real panel in _pt.
	f := url.Values{"_action": {"start"}, "override_pin": {dataAPITestManagerPIN}, "_pt": {r.panel}}
	rec := r.as(r.manager(), http.MethodPost, "/plugin/views/setup", f, map[string]string{"HX-Target": r.panel + "-alert"})
	if rec.Code != http.StatusOK || rec.Header().Get("X-UT-Response") == "elevation-prompt" {
		t.Fatalf("approved post = %d %v\n%s", rec.Code, rec.Header(), rec.Body.String())
	}
	if r.askCount() != 1 {
		t.Fatalf("asked %d times, want 1", r.askCount())
	}
	ask := r.asks[0]
	ap, _ := ask["approved"].(map[string]any)
	if ap["by"] != r.mgr || ap["role"] != "manager" {
		t.Errorf("approved = %v", ask["approved"])
	}
	raw, _ := json.Marshal(ask)
	if strings.Contains(string(raw), dataAPITestManagerPIN) || strings.Contains(string(raw), "override_pin") || strings.Contains(string(raw), "_pt") {
		t.Errorf("the PIN or core's own fields reached the plugin: %s", raw)
	}
	// The answer goes back into the panel, not the message box.
	if rec.Header().Get("HX-Retarget") != "#"+r.panel || rec.Header().Get("HX-Reswap") != "innerHTML" {
		t.Errorf("retarget %q reswap %q", rec.Header().Get("HX-Retarget"), rec.Header().Get("HX-Reswap"))
	}
	if !strings.Contains(rec.Body.String(), `hx-target="#`+r.panel+`"`) {
		t.Errorf("the answer is drawn as the panel's body:\n%s", rec.Body.String())
	}
}

func TestApprove_AnActionWithoutApprovalIsAskedAtOnceAndCarriesNone(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	rec := r.post("cancel", "", nil)
	if rec.Code != http.StatusOK || r.askCount() != 1 {
		t.Fatalf("cancel: %d asks=%d", rec.Code, r.askCount())
	}
	if _, has := r.asks[0]["approved"]; has {
		t.Errorf("an unapproved action must not carry approved: %v", r.asks[0])
	}
}

func TestApprove_ForgedPINFieldOnAnUnapprovedActionIsNotForwardedAndNotTrusted(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	rec := r.post("cancel", dataAPITestManagerPIN, nil)
	if rec.Code != http.StatusOK || r.askCount() != 1 {
		t.Fatalf("cancel with a stray PIN: %d asks=%d", rec.Code, r.askCount())
	}
	if _, has := r.asks[0]["approved"]; has {
		t.Errorf("a stray PIN on an action that asks none must not mint an approval: %v", r.asks[0])
	}
	if f, _ := r.asks[0]["form"].(map[string]any); len(f) != 0 {
		t.Errorf("the PIN leaked into the form: %v", f)
	}
}

func TestApprove_RedrawWithoutTheApprovalDropsTheRule(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	r.mu.Lock()
	r.viewD = plainDoc
	r.mu.Unlock()
	r.draw()
	if rec := r.post("start", "", nil); rec.Header().Get("X-UT-Response") == "elevation-prompt" {
		t.Errorf("the plugin dropped the approval in its latest document, core must follow it")
	}
}

func TestApprove_ASessionThatMayNotChangeSettingsCannotApprove(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	f := url.Values{"_action": {"start"}, "override_pin": {dataAPITestManagerPIN}}
	rec := r.as(auth.User{ID: "c1", Role: "cashier"}, http.MethodPost, "/plugin/views/setup", f, map[string]string{"HX-Target": r.panel})
	if r.askCount() != 0 {
		t.Fatalf("a cashier's post reached the plugin (%d): %d", r.askCount(), rec.Code)
	}
}

func TestApprove_AnApproveFormWithAFilePartIsRefused(t *testing.T) {
	r := newApproveRig(t)
	r.draw()
	body := "--b\r\nContent-Disposition: form-data; name=\"_action\"\r\n\r\nstart\r\n--b--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/plugin/views/setup", strings.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", r.panel)
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, auth.WithUser(req, r.manager()))
	if r.askCount() != 0 || rec.Code < 400 {
		t.Errorf("a multipart post of an approve action must be refused: %d asks=%d", rec.Code, r.askCount())
	}
}

func TestRefresh_TheDrawnPanelPollsItsOwnRouteAndNoChangeAnswers204(t *testing.T) {
	r := newApproveRig(t)
	r.mu.Lock()
	r.viewD = refreshDoc
	r.mu.Unlock()
	body := r.draw().Body.String()
	m := regexp.MustCompile(`hx-get="([^"]*_refresh=1[^"]*)" hx-trigger="every 5s" hx-target="#` + r.panel + `"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the panel must poll its own route every 5 s into itself:\n%s", body)
	}
	u := html.UnescapeString(m[1])
	if !strings.HasPrefix(u, "/plugin/views/setup?") {
		t.Fatalf("poll url %q", u)
	}
	rec := r.as(r.manager(), http.MethodGet, u, nil, map[string]string{"HX-Target": r.panel})
	if rec.Code != http.StatusNoContent || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("an unchanged document must answer 204 no-store: %d %v", rec.Code, rec.Header())
	}
	// A changed document is drawn again (and carries the new fingerprint).
	r.mu.Lock()
	r.viewD = strings.Replace(refreshDoc, "waiting", "connected", 1)
	r.mu.Unlock()
	rec = r.as(r.manager(), http.MethodGet, u, nil, map[string]string{"HX-Target": r.panel})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "connected") || !strings.Contains(rec.Body.String(), "every 5s") {
		t.Fatalf("a changed document must be swapped in: %d\n%s", rec.Code, rec.Body.String())
	}
	// The refresh parameters are core's, never the plugin's.
	if p, _ := r.lastPay["params"].(map[string]any); p["_refresh"] != nil || p["_seen"] != nil {
		t.Errorf("core's refresh parameters reached the plugin: %v", p)
	}
}

func TestRefresh_AnActionAnswerThatKeepsRefreshingKeepsPolling(t *testing.T) {
	r := newApproveRig(t)
	r.mu.Lock()
	r.actD = refreshDoc
	r.mu.Unlock()
	rec := r.post("cancel", "", nil)
	if !strings.Contains(rec.Body.String(), `hx-trigger="every 5s"`) {
		t.Errorf("the answer's refresh must be drawn:\n%s", rec.Body.String())
	}
}

func TestRefresh_AlsoWorksOnAPluginPage(t *testing.T) {
	r := newApproveRig(t)
	r.mu.Lock()
	r.viewD = refreshDoc
	r.mu.Unlock()
	rec := r.as(r.manager(), http.MethodGet, "/plugin/views", nil, map[string]string{"HX-Target": "plugin-view"})
	body := rec.Body.String()
	m := regexp.MustCompile(`hx-get="([^"]*_refresh=1[^"]*)" hx-trigger="every 5s" hx-target="#plugin-view"`).FindStringSubmatch(body)
	if rec.Code != http.StatusOK || m == nil {
		t.Fatalf("the page must poll itself: %d\n%s", rec.Code, body)
	}
	u := html.UnescapeString(m[1])
	if rec := r.as(r.manager(), http.MethodGet, u, nil, map[string]string{"HX-Target": "plugin-view"}); rec.Code != http.StatusNoContent {
		t.Fatalf("page refresh with no change = %d, want 204: %s", rec.Code, rec.Body.String())
	}
	r.mu.Lock()
	r.viewD = strings.Replace(refreshDoc, "waiting", "changed", 1)
	r.mu.Unlock()
	rec = r.as(r.manager(), http.MethodGet, u, nil, map[string]string{"HX-Target": "plugin-view"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "changed") || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("page refresh with a change = %d (a bare fragment is wanted)\n%s", rec.Code, rec.Body.String())
	}
}

func TestRefresh_NoRefreshNoPoller(t *testing.T) {
	r := newApproveRig(t)
	if strings.Contains(r.draw().Body.String(), "_refresh=1") {
		t.Error("a document without refresh must not poll")
	}
	_ = plugins.ProvidersSlot
}

// pageRow is a slot entry identified the way the panel id is derived.
func pageRow(plugin, key string) data.PageEntryRow {
	return data.PageEntryRow{PluginID: map[string]string{"views": viewPluginID}[plugin], EntryKey: key}
}
