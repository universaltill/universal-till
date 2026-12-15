package pages

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/devicepay"
)

// ADR-0235 / ut-docs#7093: the on-reader app's web layer. The switch is the
// install channel (buildinfo.OnReaderApp), decided on the server.

// readerMarkers are the strings only a reader page may carry.
var readerMarkers = []string{"on-reader", "reader.css", "reader.js", "reader-paying", "nav-reader-settings", "pay-card-unavailable", "reader-card-unavailable", "reader-unavailable"}

func TestOnReader_FlagOffRendersNoReaderMarkupAndKeepsTheCameraControls(t *testing.T) {
	mux, _ := newIndexAndButtonsMux(t)
	home := getOK(t, mux, "/")
	for _, m := range readerMarkers {
		if strings.Contains(home, m) {
			t.Errorf("flag off: page carries reader marker %q", m)
		}
	}
	for _, want := range []string{`id="barcode-scan-open"`, `id="barcode-scan-overlay"`, "/public/qr-scan.js", "/public/join-scan.js"} {
		if !strings.Contains(home, want) {
			t.Errorf("flag off: page lost %q", want)
		}
	}
}

func TestOnReader_FlagOnClassesCssNoCameraPayingPanelDrawerEntry(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	mux, _ := newIndexAndButtonsMux(t)
	home := getOK(t, mux, "/")
	for _, want := range []string{
		`on-reader"`, // body class
		`data-shell-classes="`,
		`/public/reader.css?v=`, `/public/reader.js?v=`,
		`id="reader-paying"`, `id="reader-paying-cancel"`,
		`href="/reader/open/reader_settings"`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("flag on: missing %q", want)
		}
	}
	// data-shell-classes must carry the class too (hx-boost swaps re-read it).
	i := strings.Index(home, `data-shell-classes="`)
	if end := strings.Index(home[i+20:], `"`); !strings.Contains(home[i:i+20+end], "on-reader") {
		t.Error("data-shell-classes lacks on-reader: the class would vanish after the first navigation")
	}
	// ADR-0235 amended 2026-12-09: the sell screen's barcode scan (back/front camera) runs on the reader;
	// the AI identify overlay, the join QR scan and the focus-stealing script stay off.
	for _, want := range []string{"barcode-scan-open", "barcode-scan-overlay", "barcode-scan-switch", "/public/qr-scan.js"} {
		if !strings.Contains(home, want) {
			t.Errorf("flag on: %q must be rendered (the reader scans barcodes with its camera)", want)
		}
	}
	for _, gone := range []string{"plugin-identify-overlay", "/public/join-scan.js", "document.currentScript.parentNode.querySelector('input[name=code]')"} {
		if strings.Contains(home, gone) {
			t.Errorf("flag on: %q must not be rendered (no AI identify, no focus-steal)", gone)
		}
	}
}

func TestReaderAssets_NoDvhNoPhysicalSides(t *testing.T) {
	root := repoRootForTest(t)
	css := readFileForTest(t, root+"/web/public/reader.css")
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "") // comments may name what is avoided
	for _, bad := range []string{"dvh", "svh", ":has(", "@container", "inset:", "aspect-ratio", "margin-left", "margin-right", "padding-left", "padding-right", "left:", "right:", "text-align: left", "text-align: right"} {
		if strings.Contains(css, bad) {
			t.Errorf("reader.css must not use %q (old WebView / RTL)", bad)
		}
	}
	for _, line := range strings.Split(css, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "body.on-reader") || l == "" || strings.HasPrefix(l, "/*") || strings.HasPrefix(l, "*") || strings.HasPrefix(l, "}") || strings.Contains(l, ":") || strings.HasSuffix(l, ",") || strings.HasSuffix(l, "*/") {
			continue
		}
		t.Errorf("reader.css rule outside body.on-reader scope: %q", l)
	}
}

func TestOnReader_PickerHasNoKeyedEntryAndHidesTheList(t *testing.T) {
	mux, dp := pickerRig(t)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	rp.state = stateAnswer(nil)
	addReader(t, dp, rp, "Reader A", "tmr_A")
	get := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pos/card-readers?method=demopay&source=pos", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("picker = %d %.300s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	off := get()
	if !strings.Contains(off, "card-reader-external") || strings.Contains(off, `card-reader-list" role="radiogroup" aria-labelledby="card-reader-picker-title" hidden`) {
		t.Fatal("flag off: picker must be unchanged (keyed block present, list visible)")
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	on := get()
	for _, bad := range []string{"card-reader-external", `name="auth_code"`, `name="last4"`} {
		if strings.Contains(on, bad) {
			t.Errorf("reader picker must not render %q (no keyed card/auth entry, Stripe review)", bad)
		}
	}
	if !strings.Contains(on, `aria-labelledby="card-reader-picker-title" hidden>`) {
		t.Error("reader picker: the radio list must be hidden (one built-in reader, no choice)")
	}
}

func TestOnReader_OnlyTheBuiltInTapRowIsEligibleAndNoRowCanBeAdded(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	cloud := data.CardReader{Kind: data.CardReaderKindCloud, Transport: "cloud"}
	if data.ValidCardReaderPair(cloud.Kind, cloud.Transport) && readerEligible(cloud, readerSourcePOS) {
		t.Error("a cloud row must not be offered on the reader")
	}
	ext := data.CardReader{Kind: data.CardReaderKindExternal, MethodKey: data.PaymentMethodCardExternal, Transport: "manual"}
	if data.ValidCardReaderPair(ext.Kind, ext.Transport) && readerEligible(ext, readerSourcePOS) {
		t.Error("an external (keyed) row must not be offered on the reader")
	}
	mux, dp := authRig(t)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	_ = rp
	rec := postReaderForm(t, mux, "/settings/card-readers", "manager", url.Values{"method_key": {"demopay"}, "name": {"Second"}, "reader_ref": {"tmr_2"}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("adding a reader on the reader app = %d, want 409", rec.Code)
	}
	rec = postReaderForm(t, mux, "/settings/card-readers", "manager", url.Values{"kind": {"external"}, "name": {"Own terminal"}})
	if rec.Code != http.StatusConflict {
		t.Fatalf("adding an external row on the reader app = %d, want 409", rec.Code)
	}
}

func TestOnReader_AppRoutes(t *testing.T) {
	e := tapSettingsRig(t)
	registerReaderApp(e.mux.(*http.ServeMux), e.dp)

	// Off the reader: the open-settings routes do not exist for anyone.
	if rec := e.do("manager", "POST", "/api/reader/open-settings", url.Values{"name": {"network"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("flag off open-settings = %d, want 404", rec.Code)
	}
	// Tester N1: the cashier's reader Cancel is not a live route on any other
	// build (a phone's Tap to Pay cancels through /pay/tap/check cancel=1).
	if rec := e.do("manager", "POST", "/pay/tap/cancel", url.Values{}); rec.Code != http.StatusNotFound {
		t.Fatalf("flag off /pay/tap/cancel = %d, want 404", rec.Code)
	}
	if rec := e.do("manager", "GET", "/reader/open/network", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("flag off GET /reader/open/network = %d, want 404", rec.Code)
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	if rec := e.do("manager", "POST", "/api/reader/open-settings", url.Values{"name": {"network"}}); rec.Code != http.StatusNoContent {
		t.Fatalf("manager open-settings = %d, want 204", rec.Code)
	}
	if rec := e.do("cashier", "POST", "/api/reader/open-settings", url.Values{"name": {"network"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier open-settings = %d, want 403 (permission is server-side, not link visibility)", rec.Code)
	}
	for _, name := range []string{"stripe://settings/", "../x", "", "other", "bypass_admin_menu_passcode"} {
		if rec := e.do("manager", "POST", "/api/reader/open-settings", url.Values{"name": {name}}); rec.Code != http.StatusBadRequest {
			t.Errorf("open-settings name %q = %d, want 400", name, rec.Code)
		}
	}
	if rec := e.do("manager", "GET", "/reader/open/network", nil); rec.Code != http.StatusNoContent {
		t.Errorf("GET /reader/open/network = %d, want 204", rec.Code)
	}
	if rec := e.do("manager", "GET", "/reader/open/nope", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /reader/open/nope = %d, want 404", rec.Code)
	}
	if rec := e.do("cashier", "POST", "/pay/tap/cancel", url.Values{}); rec.Code != http.StatusNoContent {
		t.Errorf("cashier cancel = %d, want 204 (any signed-in role may cancel)", rec.Code)
	}
	req := httptest.NewRequest("POST", "/pay/tap/cancel", nil)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("signed-out cancel = %d, want 401", rec.Code)
	}
	_ = auth.User{}
}

func TestOnReader_TapSettingsReaderVariant(t *testing.T) {
	e := tapSettingsRig(t)
	get := func(role string) string {
		rec := e.do(role, "GET", "/settings/tap-to-pay/status", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", role, rec.Code)
		}
		return rec.Body.String()
	}
	if off := get("manager"); strings.Contains(off, "reader-settings-rows") || !strings.Contains(off, `data-testid="tap-education"`) || !strings.Contains(off, `data-testid="tap-step-device"`) {
		t.Fatal("flag off: the iPhone page must be unchanged")
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	mgr := get("manager")
	for _, want := range []string{"reader-open-reader_settings", "reader-open-network", "reader-open-registration", "reader-open-appearance", "reader-passcode-note"} {
		if !strings.Contains(mgr, want) {
			t.Errorf("manager reader page missing %q", want)
		}
	}
	for _, bad := range []string{`data-testid="tap-education"`, `data-testid="tap-step-device"`, "stripe://"} {
		if strings.Contains(mgr, bad) {
			t.Errorf("reader page must not contain %q", bad)
		}
	}
	if devicepay.RegisteredBridge() == nil {
		t.Fatal("rig must register a bridge")
	}
}

// ---- ux.md round 2 (D5/D6): no record-only card tender on the reader ----

// readerIndexRig is the tap settings rig (real auth, a manager and a cashier,
// the stripe_tap entry) with the sale screen registered.
func readerIndexRig(t *testing.T) *tapSettingsEnv {
	t.Helper()
	e := tapSettingsRig(t)
	registerIndex(e.mux.(*http.ServeMux), e.dp)
	return e
}

func (e *tapSettingsEnv) home(t *testing.T, role string) string {
	t.Helper()
	rec := e.do(role, http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s GET / = %d %.300s", role, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// offerReader makes the built-in reader offered: a ready bridge, the
// stripe_tap method active and managed, and its tap_to_pay row.
func (e *tapSettingsEnv) offerReader(t *testing.T) {
	t.Helper()
	e.bridge.setCaps(capsReady)
	cardreaders.TapToPayAvailable = func() bool { return true }
	t.Cleanup(func() { cardreaders.TapToPayAvailable = func() bool { return false } })
	cardreaders.SharedCache().Reset()
	for _, q := range []string{
		`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('hr-tap', 'com.universaltill.payment-stripe', 'payment.stripe_tap.readers', 'h', 1)`,
		`INSERT INTO payment_methods (id, name, type, is_active, sort_order, plugin_id) VALUES ('stripe_tap', 'Pay stripe_tap', 'card', 1, 9, 'com.universaltill.payment-stripe')`,
	} {
		if _, err := e.dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := data.NewCardReaderRepo(e.dp.Db).Create(context.Background(), data.CardReader{Name: "Built-in", MethodKey: "stripe_tap", PluginID: e.plugin, ReaderRef: "tap_1", Kind: data.CardReaderKindTapToPay, Transport: data.CardReaderTransportDeviceOwn, Source: data.CardReaderSourceDevice}); err != nil {
		t.Fatal(err)
	}
}

var readerCardUnavailableText = html.EscapeString("The card reader isn't ready, so cards can't be taken now.")

func TestOnReader_NoRecordOnlyCard_ReaderNotOffered(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e := readerIndexRig(t)
	devicepay.SetBridge(nil)
	for _, role := range []string{"cashier", "manager"} {
		page := e.home(t, role)
		btn := regexp.MustCompile(`<button[^>]*data-testid="pay-card-unavailable"[^>]*>`).FindString(page)
		if btn == "" || !strings.Contains(btn, " disabled") || !strings.Contains(btn, `aria-describedby="reader-card-unavailable-reason"`) {
			t.Errorf("%s: missing disabled pay-card-unavailable button: %q", role, btn)
		}
		for _, want := range []string{readerCardUnavailableText, `data-method="cash"`, `data-testid="reader-card-unavailable"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: missing %q", role, want)
			}
		}
		for _, bad := range []string{`data-method="card"`, `data-method="card_external"`, `"method":"card"`, `<option value="card"`, `<option value="card_external"`} {
			if strings.Contains(page, bad) {
				t.Errorf("%s: a record-only card tender is offered on the reader: %q", role, bad)
			}
		}
		switch role {
		case "cashier":
			if !strings.Contains(page, `data-testid="reader-card-ask-manager"`) || strings.Contains(page, `data-testid="reader-card-open-settings"`) {
				t.Error("cashier: must see 'Ask a manager', never the reader settings link")
			}
		case "manager":
			if !strings.Contains(page, `href="/reader/open/reader_settings" data-reader-open="reader_settings" data-testid="reader-card-open-settings"`) || strings.Contains(page, `data-testid="reader-card-ask-manager"`) {
				t.Error("manager: must see the reader settings link")
			}
		}
	}
}

func TestOnReader_NoRecordOnlyCard_ReaderOffered(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e := readerIndexRig(t)
	e.offerReader(t)
	page := e.home(t, "cashier")
	if !regexp.MustCompile(`(?s)id="pay-card-readers".*?>Card reader<`).MatchString(page) {
		t.Error(`the offered reader must be the "Card reader" button`)
	}
	for _, bad := range []string{`data-method="card"`, `data-method="card_external"`, "pay-card-unavailable", "reader-card-unavailable", `<option value="card"`} {
		if strings.Contains(page, bad) {
			t.Errorf("reader offered: must not render %q", bad)
		}
	}
}

func TestOnReader_EmptyMethodsFallbackIsCashOnly(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e := readerIndexRig(t)
	devicepay.SetBridge(nil)
	if _, err := e.dp.Db.Exec(`UPDATE payment_methods SET is_active = 0`); err != nil {
		t.Fatal(err)
	}
	page := e.home(t, "cashier")
	if !strings.Contains(page, `"method":"cash"`) {
		t.Error("the empty-methods fallback must keep Cash")
	}
	if strings.Contains(page, `"method":"card"`) || strings.Contains(page, `<option value="card"`) {
		t.Error("the empty-methods fallback must not offer the record-only Card on the reader")
	}
	if !strings.Contains(page, `data-testid="pay-card-unavailable"`) {
		t.Error("the fallback grid must still say the card reader is not available")
	}
}

func TestOnReader_TenderRefusesRecordOnlyCard(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e := readerIndexRig(t)
	devicepay.SetBridge(nil)
	scan(t, e.dp)
	tender := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(body))
		if strings.HasPrefix(body, "{") {
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded") // the Pay grid / pay panel form
		}
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, auth.WithUser(req, e.users["cashier"]))
		return rec
	}
	notReady := html.EscapeString("The card reader isn't ready. Nothing was charged.")
	for name, body := range map[string]string{
		"card":          "method=card&amount=120",
		"card_external": "method=card_external&amount=120",
		"split":         tenderBody(leg("card", 60, ""), leg("cash", 60, "")),
	} {
		rec := tender(body)
		b := rec.Body.String()
		if !strings.Contains(b, `id="tap-panel"`) || !strings.Contains(b, "start_failed") || !strings.Contains(b, notReady) || strings.Contains(b, "iPhone") {
			t.Errorf("%s: want the reader not_ready start_failed panel, got %d %.600s", name, rec.Code, b)
		}
		if n := countRows(t, e.dp, "SELECT COUNT(*) FROM payments"); n != 0 {
			t.Fatalf("%s: %d payment rows written, want 0", name, n)
		}
		if n := countRows(t, e.dp, "SELECT COUNT(*) FROM sales"); n != 0 {
			t.Fatalf("%s: %d sales written, want 0", name, n)
		}
		if lock := e.dp.Engine.TenderLock(); lock != "" {
			t.Fatalf("%s: basket locked (%q)", name, lock)
		}
	}
	if _, err := e.dp.Db.Exec(`UPDATE payment_methods SET is_active = 0 WHERE id = 'card'`); err != nil {
		t.Fatal(err)
	}
	if b := tender("method=card&amount=120").Body.String(); !strings.Contains(b, notReady) {
		t.Errorf("an inactive record-only card must be refused too: %.300s", b)
	}
	if rec := tender(tenderBody(leg("cash", 120, ""))); rec.Code != http.StatusOK {
		t.Fatalf("cash after the refusals = %d %.300s", rec.Code, rec.Body.String())
	}
	if n := countRows(t, e.dp, "SELECT COUNT(*) FROM payments WHERE method_id = 'cash'"); n != 1 {
		t.Fatalf("cash payments = %d, want 1", n)
	}
	if n := countRows(t, e.dp, "SELECT COUNT(*) FROM payments"); n != 1 {
		t.Fatalf("payments = %d, want exactly the one cash payment", n)
	}
}

func TestOnReader_TapSettingsNoBridge(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	e := tapSettingsRig(t)
	devicepay.SetBridge(nil)
	check := func(label, page string) {
		t.Helper()
		for _, want := range []string{`data-testid="reader-unavailable"`, html.EscapeString("The card reader isn't ready on this device."),
			`data-testid="reader-open-reader_settings"`, `data-testid="reader-open-network"`, `data-testid="reader-open-registration"`, `data-testid="reader-open-appearance"`,
			`data-testid="reader-passcode-note"`} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: missing %q", label, want)
			}
		}
		for _, bad := range []string{"iPhone", "Apple", "Tap to Pay", `data-testid="tap-unavailable"`} {
			if strings.Contains(page, bad) {
				t.Errorf("%s: must not contain %q", label, bad)
			}
		}
	}
	rec := e.do("manager", http.MethodGet, "/settings/tap-to-pay/status", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	check("manager", rec.Body.String())
	// settings without plugin_management still sees the rows (same predicate
	// as POST /api/reader/open-settings).
	if _, err := e.dp.Db.Exec(`DELETE FROM role_permissions WHERE role = 'manager' AND action = 'plugin_management'`); err != nil {
		t.Fatal(err)
	}
	rec = e.do("manager", http.MethodGet, "/settings/tap-to-pay/status", nil)
	check("manager without plugin_management", rec.Body.String())
}

func TestOnReader_FlagOffRecordOnlyCardAndNoBridgePagesUnchanged(t *testing.T) {
	e := readerIndexRig(t)
	devicepay.SetBridge(nil)
	page := e.home(t, "cashier")
	if !strings.Contains(page, `data-method="card"`) {
		t.Error("flag off: the Card button must stay")
	}
	for _, bad := range []string{"pay-card-unavailable", "reader-card-unavailable", "reader-unavailable"} {
		if strings.Contains(page, bad) {
			t.Errorf("flag off: %q must not render", bad)
		}
	}
	rec := e.do("manager", http.MethodGet, "/settings/tap-to-pay/status", nil)
	if b := rec.Body.String(); !strings.Contains(b, `data-testid="tap-unavailable"`) || !strings.Contains(b, html.EscapeString("Tap to Pay on iPhone isn't available on this device.")) || strings.Contains(b, "reader-unavailable") {
		t.Errorf("flag off: the no-bridge page must be unchanged: %.400s", b)
	}
	if _, err := e.dp.Db.Exec(`UPDATE payment_methods SET is_active = 0`); err != nil {
		t.Fatal(err)
	}
	if page = e.home(t, "cashier"); !strings.Contains(page, `"method":"card"`) {
		t.Error(`flag off: the empty-methods fallback must keep {"method":"card"}`)
	}
	if _, err := e.dp.Db.Exec(`UPDATE payment_methods SET is_active = 1 WHERE id IN ('cash','card')`); err != nil {
		t.Fatal(err)
	}
	scan(t, e.dp)
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("card", 120, ""))))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, auth.WithUser(req, e.users["cashier"]))
	if n := countRows(t, e.dp, "SELECT COUNT(*) FROM payments WHERE method_id = 'card'"); n != 1 {
		t.Fatalf("flag off: a card tender must still record method_id=card (got %d rows, %d %.300s)", n, rr.Code, rr.Body.String())
	}
}

// Review R13: on the reader the settings page's `?` opens the generic card
// readers topic, never "Tap to Pay on iPhone". Flag off it is unchanged.
func TestOnReader_TapSettingsHelpLinkIsNotTheIPhoneTopic(t *testing.T) {
	e := tapSettingsRig(t)
	get := func() string {
		rec := e.do("manager", http.MethodGet, "/settings/tap-to-pay", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /settings/tap-to-pay = %d", rec.Code)
		}
		return rec.Body.String()
	}
	if off := get(); !strings.Contains(off, `href="/help/tap-to-pay"`) {
		t.Fatal("flag off: the page must keep its Tap to Pay help link")
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	on := get()
	if i := strings.Index(on, `href="/help/tap-to-pay"`); i >= 0 {
		t.Errorf("reader: the ? link must not open the Tap to Pay on iPhone topic: %q", on[max(0, i-300):i+60])
	}
	if !strings.Contains(on, `href="/help/card-readers"`) {
		t.Error("reader: the ? link must open the card readers topic")
	}
}
