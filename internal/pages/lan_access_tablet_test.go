package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/lanaccess"
	"github.com/universaltill/universal-till/internal/lanandroid"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
)

// ADR-0228 (ut-docs#7327): the Android LAN server setting. Everything here
// runs with the Android rules switched on for the process.

type tabletEnv struct {
	mux      *http.ServeMux
	d        *common.Deps
	dir      string
	restarts int
	saleOpen bool
}

// newTabletEnv enables the Android rules, points the data dir at a temp dir,
// and registers the LAN access routes on a fresh mux. boundOpen is what the
// listener was bound as when the till started.
func newTabletEnv(t *testing.T, boundOpen bool) *tabletEnv {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	lanandroid.SetEnabled(false) // the deps helper registers the routes; do that as desktop
	_, d, _ := newPairingAPITestDeps(t)
	env := &tabletEnv{d: d, dir: t.TempDir()}
	prevData := paths.DataDir()
	paths.Init(env.dir)
	lanandroid.SetEnabled(true)
	lanandroid.SetBoundOpen(boundOpen)
	prevRestart, prevSale := lanRestart, lanSaleOpen
	lanRestart = func() { env.restarts++ }
	lanSaleOpen = func(*common.Deps) bool { return env.saleOpen }
	t.Cleanup(func() {
		paths.Init(prevData)
		lanandroid.SetEnabled(false)
		lanandroid.SetBoundOpen(false)
		lanandroid.SetDBValue(nil)
		lanaccess.SetPolicy(nil)
		lanaccess.SetAndroidPolicy(nil)
		lanaccess.CloseWindow()
		lanRestart, lanSaleOpen = prevRestart, prevSale
	})
	return env
}

func (e *tabletEnv) register(t *testing.T) {
	t.Helper()
	e.mux = http.NewServeMux()
	registerLANAccess(e.mux, e.d, data.NewTillsRepo(e.d.Db))
}

func (e *tabletEnv) get(t *testing.T, key string) string {
	t.Helper()
	v, _, _ := e.d.Settings.Get(context.Background(), key)
	return v
}

func (e *tabletEnv) set(t *testing.T, key, val string) {
	t.Helper()
	if err := e.d.Settings.Set(context.Background(), key, val); err != nil {
		t.Fatal(err)
	}
}

func (e *tabletEnv) post(mode string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/settings/lan-access", strings.NewReader(url.Values{"mode": {mode}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *tabletEnv) addPairedTill(t *testing.T) {
	t.Helper()
	if _, err := data.NewTillsRepo(e.d.Db).InsertTill(context.Background(), "Till 2", "hash"); err != nil {
		t.Fatal(err)
	}
}

// --- Decision 1: Android values, default OFF ---

func TestLANAndroid_StoredAutoMissingAndJunkReadAsOff(t *testing.T) {
	env := newTabletEnv(t, false)
	ctx := context.Background()
	if got := lanAndroidMode(ctx, env.d); got != "off" {
		t.Fatalf("missing value = %q, want off (desktop reads it as auto)", got)
	}
	for _, v := range []string{"auto", "bogus", ""} {
		env.set(t, keyLANAccess, v)
		if got := lanAndroidMode(ctx, env.d); got != "off" {
			t.Fatalf("stored %q = %q, want off", v, got)
		}
	}
	env.set(t, keyLANAccess, "on")
	if got := lanAndroidMode(ctx, env.d); got != "on" {
		t.Fatalf("stored on = %q", got)
	}
}

func TestLANAndroid_AutoModeRefusedWith400(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	if rec := env.post("auto"); rec.Code != http.StatusBadRequest {
		t.Fatalf("mode=auto = %d, want 400", rec.Code)
	}
	if rec := env.post("sideways"); rec.Code != http.StatusBadRequest {
		t.Fatalf("mode=sideways = %d, want 400", rec.Code)
	}
	if env.restarts != 0 {
		t.Fatal("a refused request must not restart")
	}
}

func TestLANAndroid_AddTillShortcutUsesSettingsSwitchConfirmAndEndpoint(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/tills/add-android-lan-access", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET add-till switch = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`data-testid="lan-access-android-switch"`,
		`hx-get="/ui/settings/lan-access?confirm=on"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("add-till switch missing %q: %s", want, body)
		}
	}
	confirm := httptest.NewRecorder()
	env.mux.ServeHTTP(confirm, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access?confirm=on", nil))
	if !strings.Contains(confirm.Body.String(), `hx-post="/api/settings/lan-access"`) {
		t.Fatal("add-till switch confirmation does not reuse the existing save endpoint")
	}
	if rec := env.post("on"); rec.Code != http.StatusOK || env.restarts != 1 {
		t.Fatalf("existing switch endpoint: status=%d restarts=%d", rec.Code, env.restarts)
	}
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/tills/add-android-lan-access", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("enabled add-till shortcut = %d, want empty 204", rec.Code)
	}
}

func TestLANAndroid_FlipOnWritesBothAndRestarts(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	rec := env.post("on")
	if rec.Code != 200 {
		t.Fatalf("post on = %d %s", rec.Code, rec.Body.String())
	}
	if env.get(t, keyLANAccess) != "on" || !lanandroid.MarkerOn(env.dir) {
		t.Fatalf("both halves must be on: db=%q marker=%v", env.get(t, keyLANAccess), lanandroid.MarkerOn(env.dir))
	}
	if env.restarts != 1 {
		t.Fatalf("restarts = %d, want 1 (in-process restart to rebind)", env.restarts)
	}
	rec = env.post("off")
	if rec.Code != 200 || env.get(t, keyLANAccess) != "off" || lanandroid.MarkerOn(env.dir) {
		t.Fatalf("off: code=%d db=%q marker=%v", rec.Code, env.get(t, keyLANAccess), lanandroid.MarkerOn(env.dir))
	}
	if env.restarts != 2 {
		t.Fatalf("restarts = %d, want 2", env.restarts)
	}
}

func TestLANAndroid_FlipRefusedMidSale(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	env.saleOpen = true
	rec := env.post("on")
	if rec.Code != http.StatusConflict {
		t.Fatalf("mid-sale flip = %d, want 409", rec.Code)
	}
	if env.get(t, keyLANAccess) == "on" || lanandroid.MarkerOn(env.dir) || env.restarts != 0 {
		t.Fatal("a refused flip must change nothing and not restart")
	}
	if !strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Fatalf("refusal must be announced: %s", rec.Body.String())
	}
}

func TestLANAndroid_CashierCannotFlip(t *testing.T) {
	env := newTabletEnv(t, false)
	t.Setenv("UT_AUTH", "") // auth on; no signed-in user on the request
	env.register(t)
	if rec := env.post("on"); rec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated/cashier flip = %d, want 403", rec.Code)
	}
	if lanandroid.MarkerOn(env.dir) || env.get(t, keyLANAccess) == "on" {
		t.Fatal("nothing may change")
	}
}

func TestLANAndroid_FragmentIsATwoStateSwitchWithoutAuto(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access", nil))
	body := rec.Body.String()
	for _, want := range []string{`data-testid="lan-access-android"`, `role="switch"`, `aria-checked="false"`, `data-testid="lan-access-android-switch"`} {
		if !strings.Contains(body, want) {
			t.Errorf("fragment lacks %s:\n%s", want, body)
		}
	}
	for _, not := range []string{`lan-access-auto`, `lan-access-on"`, `hx-vals='{"mode":"auto"}'`} {
		if strings.Contains(body, not) {
			t.Errorf("Android fragment must not offer %s", not)
		}
	}
}

func TestLANAndroid_ConfirmDialogForTurningOn(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access?confirm=on", nil))
	body := rec.Body.String()
	for _, want := range []string{`role="dialog"`, `data-testid="lan-access-android-confirm-yes"`, `data-testid="lan-access-android-cancel"`, `autofocus`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm dialog lacks %s", want)
		}
	}
	// Default focus is on Cancel, never on "Turn on".
	yes := strings.Index(body, `data-testid="lan-access-android-confirm-yes"`)
	cancel := strings.Index(body, `data-testid="lan-access-android-cancel"`)
	af := strings.Index(body, `autofocus`)
	if af < cancel-120 || af > cancel+120 || (yes > 0 && af > yes-120 && af < yes+120) {
		t.Errorf("autofocus must sit on Cancel")
	}
}

func TestLANAndroid_FragmentReadOnlyForCashier(t *testing.T) {
	env := newTabletEnv(t, false)
	t.Setenv("UT_AUTH", "")
	env.register(t)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access", nil))
	// Current state stays visible to a cashier (ux.md): read-only, no action.
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `aria-disabled="true"`) || strings.Contains(body, "hx-post") || strings.Contains(body, "hx-get=\"/ui/settings/lan-access?confirm") {
		t.Fatalf("cashier view = %d, want a read-only row:\n%s", rec.Code, body)
	}
}

func TestLANAndroid_ReadOnlyRow(t *testing.T) {
	env := newTabletEnv(t, false)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	writeLANAccessAndroidFragment(rec, req, env.d, androidFragmentOpts{ReadOnly: true})
	body := rec.Body.String()
	if !strings.Contains(body, `aria-disabled="true"`) || strings.Contains(body, "hx-post") {
		t.Fatalf("read-only row must be aria-disabled and carry no action:\n%s", body)
	}
}

// --- Decision 2: policy ---

func TestLANAndroid_PolicyNeedsMarkerDBAndKey(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	prevTTL := lanPolicyTTL
	lanPolicyTTL = 0
	t.Cleanup(func() { lanPolicyTTL = prevTTL })
	cert, err := lantls.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restore := lantls.SetServing(nil)
	t.Cleanup(restore)

	// OFF, paired tills present, pairing window open: still closed.
	env.addPairedTill(t)
	lanaccess.OpenWindow(time.Minute)
	if lanaccess.AndroidAllowed() {
		t.Fatal("OFF must refuse even with paired tills and an open pairing window")
	}
	// DB on, no marker (restored database): closed.
	env.set(t, keyLANAccess, "on")
	lantls.SetServing(cert)
	if lanaccess.AndroidAllowed() {
		t.Fatal("a database value on with no marker must stay closed")
	}
	// Marker on, DB off: closed.
	env.set(t, keyLANAccess, "off")
	if err := lanandroid.SetMarker(env.dir, true); err != nil {
		t.Fatal(err)
	}
	if lanaccess.AndroidAllowed() {
		t.Fatal("a marker with database off must be closed")
	}
	// Both on, key present: open.
	env.set(t, keyLANAccess, "on")
	if !lanaccess.AndroidAllowed() {
		t.Fatal("marker + database on + LAN key must be open")
	}
	// Both on, no LAN key: no LAN peers.
	lantls.SetServing(nil)
	if lanaccess.AndroidAllowed() {
		t.Fatal("no LAN key means no LAN peers, never cleartext")
	}
}

func TestLANAndroid_DesktopPolicyNotInstalledOnAndroid(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	lanaccess.OpenWindow(time.Minute)
	if lanaccess.Allowed() {
		t.Fatal("the desktop policy (pairing window) must not be installed on Android")
	}
}

// --- Decision 2/5: startup reconcile and migration ---

func TestLANAndroid_StartupDisagreementResolvesToOff(t *testing.T) {
	for _, tc := range []struct {
		name         string
		marker       bool
		db           string
		boundOpen    bool
		wantRestarts int
	}{
		{"marker on, db off: bound open, must close", true, "off", true, 1},
		{"marker on, db unset: bound open, must close", true, "", true, 1},
		{"marker off, db on (restored db): bound loopback already", false, "on", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTabletEnv(t, tc.boundOpen)
			env.set(t, keyLANMigrated, "1") // not a migration case
			if tc.db != "" {
				env.set(t, keyLANAccess, tc.db)
			}
			if err := lanandroid.SetMarker(env.dir, tc.marker); err != nil {
				t.Fatal(err)
			}
			env.register(t)
			if lanandroid.MarkerOn(env.dir) {
				t.Fatal("the marker must be removed")
			}
			if env.get(t, keyLANAccess) != "off" {
				t.Fatalf("db = %q, want off", env.get(t, keyLANAccess))
			}
			if env.restarts != tc.wantRestarts {
				t.Fatalf("restarts = %d, want %d", env.restarts, tc.wantRestarts)
			}
			if env.get(t, keyLANNotice) != lanNoticeTurnedOff {
				t.Fatalf("notice = %q, want %q", env.get(t, keyLANNotice), lanNoticeTurnedOff)
			}
		})
	}
}

func TestLANAndroid_StartupAgreementLeavesThingsAlone(t *testing.T) {
	env := newTabletEnv(t, true)
	env.set(t, keyLANMigrated, "1")
	env.set(t, keyLANAccess, "on")
	if err := lanandroid.SetMarker(env.dir, true); err != nil {
		t.Fatal(err)
	}
	env.register(t)
	if !lanandroid.MarkerOn(env.dir) || env.get(t, keyLANAccess) != "on" || env.restarts != 0 || env.get(t, keyLANNotice) != "" {
		t.Fatal("agreeing ON must be left alone, no restart, no notice")
	}
	// Both off, agreeing: nothing either.
	env2 := newTabletEnv(t, false)
	env2.set(t, keyLANMigrated, "1")
	env2.register(t)
	if env2.restarts != 0 || env2.get(t, keyLANNotice) != "" {
		t.Fatal("agreeing OFF must be left alone")
	}
}

func TestLANAndroid_Migration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pairedTills int
		primaryURL  string
		wantOn      bool
		wantNotice  string
	}{
		{"main with a paired till turns on", 1, "", true, lanNoticeMigratedOn},
		{"main with none turns off, no notice (nothing was lost; a fresh install must not be told it no longer accepts)", 0, "", false, ""},
		{"additional till with a copy of the tills list turns off", 1, "http://main:8080", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTabletEnv(t, true) // pilot upgrade: the old build was bound open
			lanandroid.SetBoundOpen(false)
			for i := 0; i < tc.pairedTills; i++ {
				env.addPairedTill(t)
			}
			if tc.primaryURL != "" {
				env.set(t, "sync.primary_url", tc.primaryURL)
			}
			env.register(t)
			on := lanandroid.MarkerOn(env.dir) && env.get(t, keyLANAccess) == "on"
			if on != tc.wantOn {
				t.Fatalf("on=%v want %v (marker=%v db=%q)", on, tc.wantOn, lanandroid.MarkerOn(env.dir), env.get(t, keyLANAccess))
			}
			if !tc.wantOn && (lanandroid.MarkerOn(env.dir) || env.get(t, keyLANAccess) == "on") {
				t.Fatal("OFF must have neither half on")
			}
			if tc.wantOn && env.restarts != 1 {
				t.Fatalf("migrating ON from a loopback bind must restart once to rebind, got %d", env.restarts)
			}
			if !tc.wantOn && env.restarts != 0 {
				t.Fatalf("migrating OFF while bound loopback needs no restart, got %d", env.restarts)
			}
			if env.get(t, keyLANMigrated) == "" {
				t.Fatal("migration must record that it ran")
			}
			if env.get(t, keyLANNotice) != tc.wantNotice {
				t.Fatalf("notice = %q want %q", env.get(t, keyLANNotice), tc.wantNotice)
			}
		})
	}
}

func TestLANAndroid_MigrationRunsOnce(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t) // no tills: migrates OFF
	if env.get(t, keyLANMigrated) == "" {
		t.Fatal("not recorded")
	}
	env.addPairedTill(t) // a till is paired later; a restart must not re-migrate
	env.mux = nil
	env.register(t)
	if lanandroid.MarkerOn(env.dir) || env.get(t, keyLANAccess) == "on" {
		t.Fatal("the migration must run once, not on every start")
	}
}

func TestLANAndroid_NoticeDismiss(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	env.set(t, keyLANNotice, lanNoticeTurnedOff)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access", nil))
	if !strings.Contains(rec.Body.String(), `data-testid="lan-access-android-notice"`) {
		t.Fatalf("notice banner missing:\n%s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/lan-access/notice-dismiss", nil))
	if rec.Code != 200 || env.get(t, keyLANNotice) != "" {
		t.Fatalf("dismiss = %d notice=%q", rec.Code, env.get(t, keyLANNotice))
	}
}

// --- Decision 3: cleartext pair-request, remote set_setting ---

func TestLANAndroid_PlainHTTPPairRequestFromLANRefused(t *testing.T) {
	env := newTabletEnv(t, false)
	_ = env
	mux, _, _ := newPairingAPITestDeps(t)
	lanandroid.SetEnabled(true) // newPairingAPITestDeps reset the globals
	t.Cleanup(func() { lanandroid.SetEnabled(false) })
	rec := postPairRequest(t, mux, "Till 2", commitOf("s"), "192.168.1.50:41000")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("plain-HTTP pair-request from the LAN = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	// Loopback (the till's own WebView) is not a LAN peer.
	rec = postPairRequest(t, mux, "Till 2", commitOf("s2"), "127.0.0.1:41000")
	if rec.Code == http.StatusForbidden {
		t.Fatalf("loopback must not be refused by the cleartext rule: %s", rec.Body.String())
	}
}

func TestLANAccess_CloudDirectiveCannotWriteTheLANKey(t *testing.T) {
	for _, k := range []string{"lan.access", "lan.access.migrated", "lan.access.notice"} {
		if err := rejectRemoteLANAccessWrite(k); err == nil {
			t.Errorf("%s must not be writable by a remote directive", k)
		}
	}
	if allowedRemoteTillSettingKeys["lan.access"] {
		t.Error("lan.access must not be a remote-writable till setting (connector/set_till_setting)")
	}
	if err := rejectRemoteLANAccessWrite("store.name"); err != nil {
		t.Errorf("unrelated key refused: %v", err)
	}
}

// N10: drive the real SetSetting hook from buildCloudHooks, so deleting the
// guard lines in cloudsync_wire.go turns this red (the helper test above
// would stay green).
func TestLANAccess_CloudDirectiveHookRefusesTheLANKeys(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	hooks := buildCloudHooks(env.d, nil)
	for _, k := range []string{"lan.access", "lan.access.migrated", "lan.access.notice"} {
		if _, err := hooks.SetSetting(context.Background(), k, "on"); err == nil {
			t.Errorf("the cloud SetSetting hook accepted %s", k)
		}
		if got := env.get(t, k); got == "on" {
			t.Errorf("%s was written to %q by a remote directive", k, got)
		}
	}
	if lanandroid.MarkerOn(env.dir) {
		t.Fatal("a remote directive must never create the marker")
	}
}

// --- Decision 3 / 7: the LAN surface, re-audited through the real chain ---

var muxPatternRE = regexp.MustCompile(`"(GET|POST|PUT|PATCH|DELETE) (/[^"\s]*)"`)

// everyRegisteredRoute reads the route patterns registered by this package.
func everyRegisteredRoute(t *testing.T) map[string][]string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0) // other helpers chdir to the repo root
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(here), "*.go"))
	out := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range muxPatternRE.FindAllStringSubmatch(string(b), -1) {
			p := regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(m[2], "x")
			p = strings.TrimSuffix(p, "$")
			out[m[1]] = append(out[m[1]], p)
		}
	}
	return out
}

// lanSurfaceOpen are the unauthenticated-by-design routes inside ADR-0157's
// surface (ADR-0228 Decision 3 table); every other /api/sync/* route must
// refuse an unauthenticated LAN caller.
var lanSurfaceOpen = map[string]bool{
	"GET /api/sync/ping":            true,
	"POST /api/sync/pair-request":   true,
	"GET /api/sync/pair-requests/x": true,
	"POST /api/sync/primary-proof":  true,
	"GET /api/sync/primary-proof":   true,
	"POST /api/sync/enroll":         true, // one-time enrolment token / short code, rate limited
	"GET /api/sync/enroll":          true,
}

func TestInit_EveryRegisteredRouteOutsideTheSyncSurfaceIs403ForALANCaller(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	h := initHandlerForGuard(t, &config.Config{AuthDisabled: true})
	const lan = "192.168.1.77:50000"
	routes := everyRegisteredRoute(t)
	if len(routes["GET"])+len(routes["POST"]) < 100 {
		t.Fatalf("route scan found too few routes (%d): the regexp or the layout changed", len(routes["GET"])+len(routes["POST"]))
	}
	insideSurface := func(p string) bool {
		return p == "/healthz" || strings.HasPrefix(p, "/api/sync/")
	}
	checked := 0
	for method, paths := range routes {
		for _, p := range paths {
			if insideSurface(p) {
				continue
			}
			checked++
			if got := guardCode(h, lan, method, p); got != guardRefused {
				t.Errorf("LAN %s %s = %d, want the guard's 403", method, p, got)
			}
		}
	}
	if checked < 80 {
		t.Fatalf("only %d outside-surface routes checked", checked)
	}
}

func TestInit_EveryLANSurfaceSyncRouteChecksACredentialOrIsNamedOpen(t *testing.T) {
	h := initHandlerForGuard(t, &config.Config{})
	const lan = "192.168.1.77:50000"
	n := 0
	for method, paths := range everyRegisteredRoute(t) {
		for _, p := range paths {
			if !strings.HasPrefix(p, "/api/sync/") {
				continue
			}
			n++
			key := method + " " + p
			code := guardCode(h, lan, method, p)
			if code == guardRefused {
				t.Errorf("%s: refused by the guard, but it is inside ADR-0157's surface", key)
				continue
			}
			if lanSurfaceOpen[key] {
				continue
			}
			if code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%s: unauthenticated LAN caller got %d, want 401/403 (a bearer or request secret is required) or add it to the named open list", key, code)
			}
		}
	}
	if n < 10 {
		t.Fatalf("only %d sync routes found", n)
	}
}

// --- Decision 4: the keep-awake card (ux.md section 2) ---

type kaShell struct {
	state  string
	opened int
	err    error
}

func (k *kaShell) SetLanMode(bool)            {}
func (k *kaShell) SleepProtection() string    { return k.state }
func (k *kaShell) OpenBatterySettings() error { k.opened++; return k.err }
func (k *kaShell) DiagnosticsLine() string    { return "" }

func (e *tabletEnv) turnOn(t *testing.T) {
	t.Helper()
	e.set(t, keyLANAccess, "on")
	if err := lanandroid.SetMarker(e.dir, true); err != nil {
		t.Fatal(err)
	}
}

func (e *tabletEnv) getPath(path string) (int, string) {
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

func TestLANAndroid_KeepAwakeCardHiddenWhileOff(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t)
	setKeepAwake(&kaShell{state: "protected"})
	t.Cleanup(func() { setKeepAwake(nil) })
	_, body := env.getPath("/ui/settings/lan-access")
	if strings.Contains(body, "lan-access-android-keepawake") {
		t.Fatalf("card must not show while the setting is off:\n%s", body)
	}
	code, card := env.getPath("/ui/settings/lan-access/keep-awake")
	if code != 200 || strings.Contains(card, "keepawake-status") {
		t.Fatalf("standalone card while off = %d, want empty:\n%s", code, card)
	}
}

func TestLANAndroid_KeepAwakeCardStates(t *testing.T) {
	cases := []struct {
		raw        string
		wantTID    string
		wantText   string
		wantRole   string
		notProtect bool
	}{
		{"protected", "keepawake-status-protected", "Protected from sleep", `role="status"`, false},
		{"partial:2", "keepawake-status-partial", "Not fully protected: 2 things to fix", `role="alert"`, true},
		{"unknown", "keepawake-status-unknown", "Cannot check battery settings on this tablet", `role="alert"`, true},
		{"", "keepawake-status-unknown", "Cannot check battery settings on this tablet", `role="alert"`, true},
		{"PROTECTED yes", "keepawake-status-unknown", "Cannot check battery settings on this tablet", `role="alert"`, true},
	}
	for _, c := range cases {
		t.Run(c.raw, func(t *testing.T) {
			env := newTabletEnv(t, true)
			env.register(t)
			env.turnOn(t)
			setKeepAwake(&kaShell{state: c.raw})
			t.Cleanup(func() { setKeepAwake(nil) })
			_, body := env.getPath("/ui/settings/lan-access")
			if !strings.Contains(body, `data-testid="lan-access-android-keepawake"`) {
				t.Fatalf("card missing while on:\n%s", body)
			}
			if !strings.Contains(body, c.wantTID) || !strings.Contains(body, c.wantText) || !strings.Contains(body, c.wantRole) {
				t.Errorf("want %s / %q / %s in:\n%s", c.wantTID, c.wantText, c.wantRole, body)
			}
			if c.notProtect && strings.Contains(body, "Protected from sleep") {
				t.Errorf("must never claim protected for %q", c.raw)
			}
			for _, want := range []string{`data-testid="keepawake-open-battery"`, `data-testid="keepawake-check-again"`, "min-height:48px"} {
				if !strings.Contains(body, want) {
					t.Errorf("card lacks %s", want)
				}
			}
		})
	}
}

func TestLANAndroid_KeepAwakeNoShellIsCannotCheck(t *testing.T) {
	env := newTabletEnv(t, true)
	env.register(t)
	env.turnOn(t)
	setKeepAwake(nil)
	_, body := env.getPath("/ui/settings/lan-access/keep-awake")
	if !strings.Contains(body, "keepawake-status-unknown") || strings.Contains(body, "Protected from sleep") {
		t.Fatalf("no shell must read as cannot check:\n%s", body)
	}
}

func TestLANAndroid_OpenBatterySettings(t *testing.T) {
	env := newTabletEnv(t, true)
	env.register(t)
	env.turnOn(t)
	sh := &kaShell{state: "partial:1"}
	setKeepAwake(sh)
	t.Cleanup(func() { setKeepAwake(nil) })
	req := httptest.NewRequest(http.MethodPost, "/api/settings/lan-access/battery-settings", nil)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != 200 || sh.opened != 1 {
		t.Fatalf("code=%d opened=%d", rec.Code, sh.opened)
	}
	// A failing shell is announced, never silent.
	sh.err = context.DeadlineExceeded
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/lan-access/battery-settings", nil))
	if !strings.Contains(rec.Body.String(), `role="alert"`) || !strings.Contains(rec.Body.String(), "Could not open") {
		t.Fatalf("failure must be announced:\n%s", rec.Body.String())
	}
}

func TestLANAndroid_OpenBatterySettingsManagerOnlyAndOnlyWhileOn(t *testing.T) {
	env := newTabletEnv(t, false)
	t.Setenv("UT_AUTH", "")
	env.register(t)
	sh := &kaShell{}
	setKeepAwake(sh)
	t.Cleanup(func() { setKeepAwake(nil) })
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/lan-access/battery-settings", nil))
	if rec.Code != http.StatusForbidden || sh.opened != 0 {
		t.Fatalf("cashier = %d opened=%d", rec.Code, sh.opened)
	}
}

func TestLANAndroid_KeepAwakeCardReadOnlyForCashier(t *testing.T) {
	env := newTabletEnv(t, true)
	t.Setenv("UT_AUTH", "")
	env.register(t)
	env.turnOn(t)
	setKeepAwake(&kaShell{state: "protected"})
	t.Cleanup(func() { setKeepAwake(nil) })
	_, body := env.getPath("/ui/settings/lan-access")
	if !strings.Contains(body, "keepawake-status-protected") || strings.Contains(body, "keepawake-open-battery") || strings.Contains(body, "/api/settings/lan-access/battery-settings") {
		t.Fatalf("cashier sees the state but has no action:\n%s", body)
	}
}

// I1: a backup from the old build carries no migrated row. Restoring it onto
// a tablet that already migrated (and is OFF) must not replay the migration.
func TestLANAndroid_OldBackupRestoredOntoMigratedOffTabletStaysOff(t *testing.T) {
	env := newTabletEnv(t, false)
	env.register(t) // fresh: migrates OFF, writes the device-side record
	if !lanandroid.MigratedDone(env.dir) {
		t.Fatal("the migration must leave a device-side record that survives a restore")
	}
	// Restore of an old backup: paired tills present, no migrated row.
	env.addPairedTill(t)
	env.set(t, keyLANMigrated, "")
	env.restarts = 0
	env.register(t)
	if lanandroid.MarkerOn(env.dir) || env.get(t, keyLANAccess) == "on" {
		t.Fatal("a restore must never turn an OFF tablet ON")
	}
	if env.restarts != 0 {
		t.Fatalf("restarts = %d, want 0", env.restarts)
	}
	if env.get(t, keyLANMigrated) == "" {
		t.Fatal("the database row should be re-recorded so the two records agree")
	}
}

// I1: an unreadable migrated flag is "do nothing", never a migration.
func TestLANAndroid_UnreadableMigratedFlagNeverTurnsOn(t *testing.T) {
	env := newTabletEnv(t, false)
	env.addPairedTill(t)
	if err := env.d.Db.Close(); err != nil {
		t.Fatal(err)
	}
	env.register(t)
	if lanandroid.MarkerOn(env.dir) {
		t.Fatal("a read error must never turn the LAN server ON")
	}
	if lanandroid.MigratedDone(env.dir) {
		t.Fatal("a read error must not record a migration that did not happen")
	}
	if env.restarts != 0 {
		t.Fatalf("restarts = %d, want 0", env.restarts)
	}
}

// I1: if the device-side record cannot be written the decision is OFF.
func TestLANAndroid_MigrationFailsClosedWhenRecordCannotBeWritten(t *testing.T) {
	env := newTabletEnv(t, false)
	env.addPairedTill(t) // would migrate ON
	if err := os.Mkdir(filepath.Join(env.dir, lanandroid.MigratedName), 0o700); err != nil {
		t.Fatal(err) // a directory where the record belongs: Lstat says not regular, rename fails
	}
	env.register(t)
	if lanandroid.MarkerOn(env.dir) || env.get(t, keyLANAccess) == "on" {
		t.Fatal("must stay OFF when the once-only record cannot be written")
	}
}

// N1: the cached Android policy must be dropped AFTER the writes of a flip
// too, so an Accept between the bump and the writes cannot re-cache true.
func TestLANAndroid_PolicyCacheResetAfterOffWrites(t *testing.T) {
	env := newTabletEnv(t, true)
	env.register(t)
	if !lanAndroidApply(context.Background(), env.d, env.dir, true) {
		t.Fatal("apply on")
	}
	before := lanPolicyGen.Load()
	if !lanAndroidApply(context.Background(), env.d, env.dir, false) {
		t.Fatal("apply off")
	}
	if lanPolicyGen.Load() < before+2 {
		t.Fatalf("the policy generation must advance before and after the writes (before=%d after=%d)", before, lanPolicyGen.Load())
	}
}

// D8: the address has no thousands separator in the port.
func TestLANAndroid_AddressLineHasNoThousandsSeparatorInPort(t *testing.T) {
	newTabletEnv(t, true)
	got := lanAddressLine("en", "192.168.1.136", "8081")
	if strings.Contains(got, "8,081") || !strings.Contains(got, "192.168.1.136:8081") {
		t.Fatalf("address line = %q, want ...192.168.1.136:8081", got)
	}
}

// N7: counts agree in number.
func TestLANAndroid_CountsAgreeInNumber(t *testing.T) {
	env := newTabletEnv(t, true)
	env.register(t)
	env.set(t, keyLANMigrated, "1")
	env.addPairedTill(t)
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access?confirm=off", nil))
	if b := rec.Body.String(); strings.Contains(b, "1 paired tills") || !strings.Contains(b, "1 paired till ") {
		t.Fatalf("one paired till must read singular:\n%s", b)
	}
	env.set(t, keyLANNotice, lanNoticeMigratedOn)
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/lan-access", nil))
	if b := rec.Body.String(); strings.Contains(b, "1 other tills") || !strings.Contains(b, "1 other till,") {
		t.Fatalf("one other till must read singular:\n%s", b)
	}
}

// setKeepAwake registers (or, with nil, clears) the Kotlin shell double.
func setKeepAwake(k lanandroid.KeepAwake) {
	if k == nil {
		lanandroid.Shell.Store(nil)
		return
	}
	lanandroid.Shell.Store(&k)
}
