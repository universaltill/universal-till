package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lanaccess"
)

// ut-docs#6955: the gate in front of a desktop main till.
func TestLANPolicy_AutoOnOffAndWindow(t *testing.T) {
	prevTTL := lanPolicyTTL // ut-docs#7091: don't sleep through the real 2 s TTL
	lanPolicyTTL = 30 * time.Millisecond
	t.Cleanup(func() { lanPolicyTTL = prevTTL })
	mux, d, _ := newPairingAPITestDeps(t)
	t.Cleanup(func() { lanaccess.SetPolicy(nil); lanaccess.CloseWindow() })
	lanaccess.CloseWindow() // other tests show codes in the same process
	_ = mux
	ctx := t.Context()

	// Fresh shop, nothing shown: closed (nobody but this PC).
	if lanaccess.Allowed() {
		t.Fatal("fresh main till must not admit other devices")
	}
	// Always / never override.
	for mode, want := range map[string]bool{lanModeOn: true, lanModeOff: false} {
		if err := d.Settings.Set(ctx, keyLANAccess, mode); err != nil {
			t.Fatal(err)
		}
		time.Sleep(lanPolicyTTL + 50*time.Millisecond)
		if got := lanaccess.Allowed(); got != want {
			t.Fatalf("mode %s: allowed=%v want %v", mode, got, want)
		}
	}
	// Garbage value reads as auto.
	_ = d.Settings.Set(ctx, keyLANAccess, "bogus")
	if lanMode(ctx, d) != lanModeAuto {
		t.Fatal("unknown mode must read as auto")
	}
	// Auto: a shown pairing code opens the gate.
	time.Sleep(lanPolicyTTL + 50*time.Millisecond)
	if lanaccess.Allowed() {
		t.Fatal("auto, no code, no other till: closed")
	}
	lanaccess.OpenWindow(time.Minute)
	if !lanaccess.Allowed() {
		t.Fatal("auto + pairing code shown: open")
	}
	// Auto: a shop with another till stays open.
	if _, err := data.NewTillsRepo(d.Db).InsertTill(ctx, "Till 2", "hash"); err != nil {
		t.Fatal(err)
	}
	if !lanDecideMode(ctx, lanMode(ctx, d), data.NewTillsRepo(d.Db)) {
		t.Fatal("auto + a second till: open")
	}
}

func TestLANAccessSettingEndpoints(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d, _ := newPairingAPITestDeps(t)
	t.Cleanup(func() { lanaccess.SetPolicy(nil) })

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-testid="lan-access-auto"`) {
		t.Fatalf("fragment: %d %s", rec.Code, rec.Body.String())
	}
	post := func(mode string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/settings/lan-access", strings.NewReader(url.Values{"mode": {mode}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, req)
		return r.Code
	}
	if c := post("sideways"); c != 400 {
		t.Fatalf("bad mode: %d", c)
	}
	if c := post("on"); c != 200 {
		t.Fatalf("save: %d", c)
	}
	if lanMode(t.Context(), d) != lanModeOn {
		t.Fatal("mode not stored")
	}
	// "Never" ends a pairing window that is open right now.
	t.Cleanup(lanaccess.CloseWindow)
	lanaccess.OpenWindow(time.Minute)
	if c := post("off"); c != 200 {
		t.Fatalf("save off: %d", c)
	}
	if lanaccess.WindowOpen() {
		t.Fatal("choosing never must close the open pairing window")
	}
}

// A cashier is sale-only: the network-access control is manager territory.
func TestLANAccessSettingEndpoints_CashierRefused(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, d, _ := newPairingAPITestDeps(t)
	t.Cleanup(func() { lanaccess.SetPolicy(nil) })

	// No signed-in user at all: refused too.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET unauthenticated: %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/settings/lan-access", strings.NewReader("mode=on"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST unauthenticated: %d", rec.Code)
	}
	if lanMode(t.Context(), d) == lanModeOn {
		t.Fatal("an unauthenticated caller changed the mode")
	}
}

// ut-docs#7347: "Never" beats a pairing window, in the policy itself.
func TestLANPolicy_NeverBeatsPairingWindow(t *testing.T) {
	prevTTL := lanPolicyTTL
	lanPolicyTTL = 30 * time.Millisecond
	t.Cleanup(func() { lanPolicyTTL = prevTTL })
	_, d, _ := newPairingAPITestDeps(t)
	t.Cleanup(func() { lanaccess.SetPolicy(nil); lanaccess.CloseWindow() })
	lanaccess.CloseWindow()
	lanaccess.SetPolicy(lanAllowed(d, data.NewTillsRepo(d.Db)))
	ctx := t.Context()

	if err := d.Settings.Set(ctx, keyLANAccess, lanModeOff); err != nil {
		t.Fatal(err)
	}
	time.Sleep(lanPolicyTTL + 50*time.Millisecond)
	lanaccess.OpenWindow(time.Minute)
	if lanaccess.Allowed() {
		t.Fatal("never + open pairing window: must stay closed")
	}
	// Switching to auto: the window counts again once the cache refreshes.
	if err := d.Settings.Set(ctx, keyLANAccess, lanModeAuto); err != nil {
		t.Fatal(err)
	}
	time.Sleep(lanPolicyTTL + 50*time.Millisecond)
	if !lanaccess.Allowed() {
		t.Fatal("auto + open pairing window: open")
	}
}

// ut-docs#7347: Show pairing code with "Never" mints no code, opens no window.
func TestEnrollToken_NeverMintsNoCodeAndOpensNoWindow(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	t.Setenv("UT_LAN_GATE", "1") // the desktop shell; see the Pi test below
	mux, d, _ := newPairingAPITestDeps(t)
	t.Cleanup(func() { lanaccess.SetPolicy(nil); lanaccess.CloseWindow() })
	lanaccess.CloseWindow()
	if err := d.Settings.Set(t.Context(), keyLANAccess, lanModeOff); err != nil {
		t.Fatal(err)
	}
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token",
			strings.NewReader("url="+url.QueryEscape("http://192.168.1.10:8080")))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := post()
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d (htmx swaps only 2xx): %s", rec.Code, body)
	}
	if !strings.Contains(body, `role="alert"`) || !strings.Contains(body, "Allow other tills on this network") {
		t.Fatalf("want the never message, got: %s", body)
	}
	if strings.Contains(body, "pairing-short-code") {
		t.Fatalf("a code was minted under Never: %s", body)
	}
	if lanaccess.WindowOpen() {
		t.Fatal("Never: the pairing window must not open")
	}
	// Auto: unchanged, shows a code and opens the window.
	if err := d.Settings.Set(t.Context(), keyLANAccess, lanModeAuto); err != nil {
		t.Fatal(err)
	}
	rec = post()
	if !strings.Contains(rec.Body.String(), "pairing-short-code") || !lanaccess.WindowOpen() {
		t.Fatalf("auto must still show a code and open the window: %s", rec.Body.String())
	}
}

// ut-docs#7347 review F1: a Pi/Linux till has no gate, so a stored Never
// decides nothing there and must not refuse a pairing code.
func TestEnrollToken_NeverWithoutGateStillMintsCode(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	t.Setenv("UT_LAN_GATE", "")
	mux, d, _ := newPairingAPITestDeps(t)
	t.Cleanup(func() { lanaccess.SetPolicy(nil); lanaccess.CloseWindow() })
	if err := d.Settings.Set(t.Context(), keyLANAccess, lanModeOff); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/sync/enroll-token",
		strings.NewReader("url="+url.QueryEscape("http://192.168.1.10:8080")))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "pairing-short-code") {
		t.Fatalf("no gate (Pi): Never must not refuse a code: %s", rec.Body.String())
	}
}
