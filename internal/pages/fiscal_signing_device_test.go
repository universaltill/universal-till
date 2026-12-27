//go:build tsecryptovision && tsesim

package pages

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice/drivers"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
)

const (
	sdTestAdminPIN = "12345678"
	sdOwnerPINVal  = "135790"
	sdMgrPINVal    = "246801"
)

// sdLogSink is a log sink safe for the many goroutines a till logs from.
type sdLogSink struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *sdLogSink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *sdLogSink) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type sdEnv struct {
	mux  *http.ServeMux
	dp   *common.Deps
	logs *sdLogSink
}

// newSDEnv is the real till wiring against the simulator: flag on, market DE,
// provider hardware_tse, driver "simulator". The card is fresh (needs_setup).
func newSDEnv(t *testing.T) *sdEnv {
	t.Helper()
	mux, dp := newFiscalSignDeps(t)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("load i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")
	dp.Cfg.DETSEProviderChoice = true
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	dp.AuthSvc = auth.NewService(dp.Db)
	registerFiscalProvider(mux, dp)
	registerFiscalDeviceHardware(mux, dp)
	logs := &sdLogSink{}
	t.Cleanup(logging.CaptureForTest(logs))
	ctx, cancel := context.WithCancel(context.Background())
	sdMu.Lock()
	sdCtx = ctx
	sdMu.Unlock()
	if err := dp.Settings.SetMany(ctx, map[string]string{
		fiscal.SigningProviderKey("DE"): fiscal.ProviderHardware,
		keySDDriver:                     "simulator",
	}); err != nil {
		t.Fatal(err)
	}
	ensureSigningDevice(ctx, dp)
	t.Cleanup(func() {
		sdMu.Lock()
		if sdRunning {
			signingdevice.Default().Stop()
		}
		sdRunning, sdWizard, sdGuard = false, nil, nil
		sdMu.Unlock()
		cancel()
		signingdevice.SetDefault(signingdevice.New())
		tse.SetLiveProbe(nil)
	})
	return &sdEnv{mux: mux, dp: dp, logs: logs}
}

func (e *sdEnv) do(t *testing.T, method, path string, form url.Values, loopback bool) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if loopback {
		req.RemoteAddr = "127.0.0.1:50000"
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

type sdSheet struct{ sid, adminPUK, timeAdminPUK, timeAdminPIN, page string }

var (
	sdSidRe   = regexp.MustCompile(`name="sid" value="([0-9a-f]+)"`)
	sdSheetRe = regexp.MustCompile(`dir="ltr">([0-9 ]+)</td>`)
)

// runWizard drives start -> pin -> (sheet) -> confirm over HTTP and returns
// the codes the sheet showed. The confirm response is the finished card.
func (e *sdEnv) runWizard(t *testing.T) (sdSheet, *httptest.ResponseRecorder) {
	t.Helper()
	rec := e.do(t, "POST", "/api/fiscal/device/setup/start", url.Values{"ack": {"no recovery"}}, true)
	if rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	m := sdSidRe.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("no session id on the PIN step: %s", rec.Body.String())
	}
	sid := m[1]
	rec = e.do(t, "POST", "/api/fiscal/device/setup/pin", url.Values{"sid": {sid}, "admin_pin": {sdTestAdminPIN}, "admin_pin2": {sdTestAdminPIN}}, true)
	if rec.Code != 200 {
		t.Fatalf("pin: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("the sheet response must be no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	cells := sdSheetRe.FindAllStringSubmatch(rec.Body.String(), -1)
	if len(cells) != 3 {
		t.Fatalf("sheet cells = %d: %s", len(cells), rec.Body.String())
	}
	sh := sdSheet{sid: sid, page: rec.Body.String(),
		adminPUK:     strings.ReplaceAll(cells[0][1], " ", ""),
		timeAdminPUK: strings.ReplaceAll(cells[1][1], " ", ""),
		timeAdminPIN: strings.ReplaceAll(cells[2][1], " ", "")}
	rec = e.do(t, "POST", "/api/fiscal/device/setup/confirm", url.Values{"sid": {sid},
		"admin_last4": {sh.adminPUK[6:]}, "time_admin_last4": {sh.timeAdminPUK[6:]}}, true)
	return sh, rec
}

func sdSettingsDump(t *testing.T, dp *common.Deps) string {
	t.Helper()
	all, err := dp.Settings.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(all)
	return string(b)
}

func sdAuditDump(t *testing.T, dp *common.Deps) string {
	t.Helper()
	rows, err := dp.Db.Query(`SELECT action, data_json FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var a, j string
		_ = rows.Scan(&a, &j)
		b.WriteString(a + " " + j + "\n")
	}
	return b.String()
}

// Tests 20 + 21 through the real handlers: the wizard completes, the card
// signs, and none of the four secrets appears in logs, audit rows, the
// settings table, the data-dir listing or any response but the sheet page.
func TestSigningDevice_WizardOverHTTPNoSecretAnywhere(t *testing.T) {
	e := newSDEnv(t)
	if st := signingdevice.Default().Status().State; st != signingdevice.StateNeedsSetup {
		t.Fatalf("fresh card state = %s", st)
	}
	sh, rec := e.runWizard(t)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), en("fiscal.device.setup.done.title")) {
		t.Fatalf("confirm/run: %d %s", rec.Code, rec.Body.String())
	}
	if v, _, _ := e.dp.Settings.Get(context.Background(), fiscal.SigningDeviceConfiguredKey("DE")); !settingIsTrue(v) {
		t.Fatal("configured must be true after the wizard")
	}
	if st := signingdevice.Default().Status().State; st != signingdevice.StateReady {
		t.Fatalf("after the wizard: %s", st)
	}
	// D11: the serial is recorded by set-up itself (the provider-change audit
	// reads it), not only after the first healthy poll.
	if v, _, _ := e.dp.Settings.Get(context.Background(), keySDSerial); strings.TrimSpace(v) == "" || v != signingdevice.Default().Status().Serial {
		t.Fatalf("fiscal.signing_device.serial = %q, want the card serial %q", v, signingdevice.Default().Status().Serial)
	}
	needles := map[string]string{"admin PIN": sdTestAdminPIN, "admin PUK": sh.adminPUK, "time admin PUK": sh.timeAdminPUK}
	hay := map[string]string{"logs": e.logs.String(), "settings": sdSettingsDump(t, e.dp), "audit": sdAuditDump(t, e.dp), "done page": rec.Body.String()}
	var listing []string
	_ = filepath.Walk(paths.Data(), func(p string, fi os.FileInfo, err error) error {
		if err == nil {
			listing = append(listing, p)
		}
		return nil
	})
	hay["data dir listing"] = strings.Join(listing, "\n")
	for where, h := range hay {
		for n, v := range needles {
			if strings.Contains(h, v) {
				t.Errorf("%s leaked into %s", n, where)
			}
		}
		if strings.Contains(h, sh.timeAdminPIN) {
			t.Errorf("time admin PIN leaked into %s", where)
		}
	}
	cred := paths.Data("fiscal", "signing_device_credential.json")
	raw, err := os.ReadFile(cred)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), sh.timeAdminPIN) || strings.Contains(string(raw), sh.adminPUK) || strings.Contains(string(raw), sdTestAdminPIN) {
		t.Fatalf("credential file must hold the TimeAdmin PIN and nothing else secret: %s", raw)
	}
	// Reload shows the sheet is gone: asking again for a session fails.
	wz, _ := sdWizardNow()
	if _, _, err := wz.Start(context.Background(), "another-owner", true); errors.Is(err, signingdevice.ErrSessionBusy) {
		t.Fatal("the session must be gone after the run")
	}
}

// Test 25 / 19: non-loopback, no flag, no provider, satellite.
func TestSigningDevice_RoutesRefuseOutsideTheLoopbackOwnerMainTill(t *testing.T) {
	e := newSDEnv(t)
	post := func(path string, lb bool) int {
		return e.do(t, "POST", path, url.Values{"ack": {"NO RECOVERY"}}, lb).Code
	}
	if c := post("/api/fiscal/device/setup/start", false); c != 403 {
		t.Fatalf("a LAN request must get 403, got %d", c)
	}
	if c := e.do(t, "GET", "/ui/fiscal/device/setup", nil, false).Code; c != 403 {
		t.Fatalf("setup page over the LAN: %d", c)
	}
	if c := e.do(t, "POST", "/api/fiscal/device/export", url.Values{}, false).Code; c != 403 {
		t.Fatalf("export over the LAN: %d", c)
	}
	// A satellite: the shop follows a main till.
	if err := e.dp.Settings.Set(context.Background(), "sync.primary_url", "http://192.0.2.10:8080"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/fiscal/device/setup/start", "/api/fiscal/device/unblock", "/api/fiscal/device/check", "/api/settings/fiscal-provider"} {
		if c := post(p, true); c != 403 && c != 409 {
			t.Fatalf("satellite POST %s = %d, want 403/409", p, c)
		}
	}
	ensureSigningDevice(context.Background(), e.dp)
	if signingdevice.Default().Status().State != signingdevice.StateOff {
		t.Fatal("a satellite must not run the service")
	}
	// Flag off: the pages do not exist.
	e.dp.Cfg.DETSEProviderChoice = false
	for _, p := range []string{"/ui/settings/fiscal-provider", "/ui/fiscal/device"} {
		if c := e.do(t, "GET", p, nil, true).Code; c != 404 {
			t.Fatalf("flag off: GET %s = %d", p, c)
		}
	}
}

// Test 8: only (flag on, hardware provider, driver registered) starts a card.
func TestSigningDevice_DefaultsOffCombinations(t *testing.T) {
	for _, flag := range []bool{false, true} {
		for _, prov := range []string{"", fiscal.ProviderNone, fiscal.ProviderHardware} {
			mux, dp := newFiscalSignDeps(t)
			_ = mux
			dp.Cfg.DETSEProviderChoice = flag
			dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
			ctx, cancel := context.WithCancel(context.Background())
			sdMu.Lock()
			sdCtx = ctx
			sdMu.Unlock()
			kv := map[string]string{keySDDriver: "simulator"}
			if prov != "" {
				kv[fiscal.SigningProviderKey("DE")] = prov
			}
			_ = dp.Settings.SetMany(ctx, kv)
			ensureSigningDevice(ctx, dp)
			running := signingdevice.Default().Status().State != signingdevice.StateOff
			want := flag && prov == fiscal.ProviderHardware
			if running != want {
				t.Errorf("flag=%v provider=%q: running=%v want %v", flag, prov, running, want)
			}
			if got := signingProviderSkipsFiskaly(ctx, dp); got != want {
				t.Errorf("flag=%v provider=%q: skips fiskaly=%v want %v (flag off must be today's behaviour)", flag, prov, got, want)
			}
			sdMu.Lock()
			if sdRunning {
				signingdevice.Default().Stop()
			}
			sdRunning, sdWizard, sdGuard = false, nil, nil
			sdMu.Unlock()
			cancel()
			signingdevice.SetDefault(signingdevice.New())
			tse.SetLiveProbe(nil)
		}
	}
}

func (e *sdEnv) installGuest(t *testing.T) {
	t.Helper()
	installFiscalSignWasmPlugin(t, e.dp, "com.test.fiscal-sign-device", "fiscalsign_device_guest")
	if _, err := e.dp.Db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('perm-dev-sign', 'com.test.fiscal-sign-device', 'device:signing', 1)`); err != nil {
		t.Fatal(err)
	}
}

func (e *sdEnv) sale(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	if _, err := e.dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	return fiscalSignTender(t, e.mux, false)
}

// Test 15: a full sale signed by the simulator through the seam; the
// evidence row and the rendered receipt carry the simulator's signature and
// serial, and both say they are not from a real TSE.
func TestSigningDevice_SaleSignedThroughTheSeam(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	e.installGuest(t)
	rec := e.sale(t)
	if rec.Code != 200 {
		t.Fatalf("tender: %d %s", rec.Code, rec.Body.String())
	}
	var saleID string
	if err := e.dp.Db.QueryRow(`SELECT id FROM sales`).Scan(&saleID); err != nil {
		t.Fatal(err)
	}
	sig, ok, err := data.NewPOSRepo(e.dp.Db).GetFiscalTSESignature(context.Background(), saleID)
	if err != nil || !ok {
		t.Fatalf("no evidence for sale %s: %v %v", saleID, ok, err)
	}
	raw, err := base64.StdEncoding.DecodeString(sig.Signature)
	if err != nil || !strings.Contains(string(raw), "NOT SIGNED BY A REAL TSE") {
		t.Fatalf("the simulator's signature must say what it is: %q %v", raw, err)
	}
	if sig.SerialNumber == "" || sig.SignatureCounter == 0 {
		t.Fatalf("evidence %+v", sig)
	}
	// The post-sale screen shows the printed paper (owner 2026-12-16), which
	// wraps a long signature over several lines: compare without whitespace.
	flat := strings.Join(strings.Fields(rec.Body.String()), "")
	for _, want := range []string{sig.Signature, sig.SerialNumber, en("receipt.paper.tse.simulator")} {
		if !strings.Contains(flat, strings.Join(strings.Fields(want), "")) {
			t.Fatalf("receipt must show %q: %s", want, rec.Body.String())
		}
	}
	if n := countAuditRows(t, e.dp, "unsigned_fiscal_signing"); n != 0 {
		t.Fatalf("a signed sale has no unsigned marker, got %d", n)
	}
	e.seedOwners(t)
	if page := e.do(t, "GET", "/ui/fiscal/device", nil, true); !strings.Contains(page.Body.String(), en("receipt.fiscal.tse.simulator")) {
		t.Fatalf("the card page must mark the simulator: %d", page.Code)
	}
}

// Test 17: the card pulled mid-sale -> proceed-and-declare; the next sale is
// refused BEFORE tender (failing_since); re-insert clears it.
func TestSigningDevice_OutageDeclaresThenBlocksNextSale(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	e.installGuest(t)
	// Germany goes live only now: the wizard refuses an unverified self-test
	// on a live shop, so the declaration comes after set-up.
	allowRealSigning(t, e.dp)
	if err := e.dp.Settings.Set(context.Background(), fiscal.KeySystemOfRecord, "true"); err != nil {
		t.Fatal(err)
	}
	if rec := e.sale(t); rec.Code != 200 || countSales(t, e.dp) != 1 {
		t.Fatalf("first sale: %d %s", rec.Code, rec.Body.String())
	}
	drivers.LastSimCard().RemoveCard()
	rec := e.sale(t)
	if rec.Code != 200 || countSales(t, e.dp) != 2 {
		t.Fatalf("a sale with the card pulled must proceed and declare, got %d %s", rec.Code, rec.Body.String())
	}
	if n := countAuditRows(t, e.dp, fiscalSignGapActionSigning); n != 1 {
		t.Fatalf("want one signing-gap row, got %d", n)
	}
	if v, _, _ := e.dp.Settings.Get(context.Background(), fiscal.SigningDeviceFailingSinceKey("DE")); strings.TrimSpace(v) == "" {
		t.Fatal("the service must have stamped failing_since")
	}
	rec = e.sale(t)
	if countSales(t, e.dp) != 2 || !strings.Contains(rec.Body.String(), html.EscapeString(en("pos.toast.fiscal_tse_failing"))) {
		t.Fatalf("the next sale must be refused before tender: code=%d sales=%d body=%.400s", rec.Code, countSales(t, e.dp), rec.Body.String())
	}
}

// Test 18: an export holds the card: tender refused with its own key.
func TestSigningDevice_ExportRunningRefusesTender(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	e.installGuest(t)
	hold, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = signingdevice.Default().Maintenance(context.Background(), "export", func(context.Context, tse.Device) error {
			close(hold)
			<-release
			return nil
		})
	}()
	<-hold
	rec := e.sale(t)
	if countSales(t, e.dp) != 0 || !strings.Contains(rec.Body.String(), en("fiscal.device.blocked.export_running")) {
		t.Fatalf("tender during an export: sales=%d body=%s", countSales(t, e.dp), rec.Body.String())
	}
	close(release)
	wg.Wait()
	if rec := fiscalSignTender(t, e.mux, false); rec.Code != 200 || countSales(t, e.dp) != 1 {
		t.Fatalf("after the export: %d %s", rec.Code, rec.Body.String())
	}
}

func (e *sdEnv) seedOwners(t *testing.T) {
	t.Helper()
	oh, _ := auth.HashPIN(sdOwnerPINVal)
	mh, _ := auth.HashPIN(sdMgrPINVal)
	if _, err := e.dp.Db.Exec(`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES ('own1','own1','Owner',?, 'admin'), ('mgr1','mgr1','Manager',?, 'manager')`, oh, mh); err != nil {
		t.Fatal(err)
	}
}

func (e *sdEnv) provider(t *testing.T, to, pin string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(t, "POST", "/api/settings/fiscal-provider", url.Values{"provider": {to}, "owner_pin": {pin}}, true)
}

// Tests 32-35: provider change: owner PIN, never a manager, clean boundary,
// export first when leaving hardware, full audit payload.
func TestFiscalProvider_ChangeNeedsOwnerPINAndCleanBoundary(t *testing.T) {
	e := newSDEnv(t)
	e.seedOwners(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	cur := func() string {
		p, _ := fiscal.ActiveProvider(context.Background(), fiscalSettingsReader(e.dp), "DE")
		return p
	}
	if rec := e.provider(t, "none", ""); rec.Code != 403 {
		t.Fatalf("no PIN: %d", rec.Code)
	}
	if rec := e.provider(t, "none", sdMgrPINVal); rec.Code != 403 {
		t.Fatalf("a manager PIN must be refused: %d", rec.Code)
	}
	if rec := e.provider(t, "none", "000000"); rec.Code != 403 || cur() != fiscal.ProviderHardware {
		t.Fatalf("a wrong PIN: %d", rec.Code)
	}
	if rec := e.provider(t, fiscal.ProviderFiskaltrust, sdOwnerPINVal); rec.Code != 409 {
		t.Fatalf("an unavailable provider: %d", rec.Code)
	}
	// An open (held) sale blocks the change.
	if _, err := e.dp.Db.Exec(`INSERT INTO held_sales(id,label,total_minor,line_count,payload) VALUES ('h1','x',100,1,'{}')`); err != nil {
		t.Fatal(err)
	}
	rec := e.provider(t, "none", sdOwnerPINVal)
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "blocked=settings.fiscal_provider.blocked.open_sale") || cur() != fiscal.ProviderHardware {
		t.Fatalf("held sale: %d %s cur=%s", rec.Code, rec.Header().Get("Location"), cur())
	}
	_, _ = e.dp.Db.Exec(`DELETE FROM held_sales`)
	// Leaving hardware needs a verified closing export that covers every signature.
	e.installGuest(t)
	if r := e.sale(t); r.Code != 200 {
		t.Fatalf("sale: %d", r.Code)
	}
	rec = e.provider(t, "none", sdOwnerPINVal)
	if !strings.Contains(rec.Header().Get("Location"), "blocked.export_first") || cur() != fiscal.ProviderHardware {
		t.Fatalf("export first: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	ex := e.do(t, "POST", "/api/fiscal/device/export", url.Values{"admin_pin": {sdTestAdminPIN}}, true)
	if ex.Code != 200 || !strings.Contains(ex.Body.String(), en("fiscal.device.export.done")) {
		t.Fatalf("export: %d %s", ex.Code, ex.Body.String())
	}
	rec = e.provider(t, "none", sdOwnerPINVal)
	if rec.Code != 303 || cur() != fiscal.ProviderNone {
		t.Fatalf("change after export: %d %s cur=%s", rec.Code, rec.Header().Get("Location"), cur())
	}
	audit := sdAuditDump(t, e.dp)
	line := ""
	for _, l := range strings.Split(audit, "\n") {
		if strings.HasPrefix(l, "changed ") {
			line = l
		}
	}
	for _, key := range []string{`"from":"hardware_tse"`, `"to":"none"`, `"actor":"own1"`, `"serial"`, `"last_tx"`, `"last_signature_counter"`, `"export_file_sha256"`} {
		if !strings.Contains(line, key) {
			t.Fatalf("audit payload misses %s: %q", key, line)
		}
	}
	if signingdevice.Default().Status().State != signingdevice.StateOff {
		t.Fatal("the service must stop when the provider goes to none")
	}
}

// Test 31: the download is owner-only, no-store, an attachment, and only
// serves what Export wrote.
func TestSigningDevice_ExportDownload(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	ex := e.do(t, "POST", "/api/fiscal/device/export", url.Values{"admin_pin": {sdTestAdminPIN}}, true)
	if ex.Code != 200 {
		t.Fatalf("export: %d %s", ex.Code, ex.Body.String())
	}
	st := signingdevice.Default().Status()
	hist, _ := signingdevice.ListExports(sdExportDir(st.Serial))
	if len(hist) != 1 {
		t.Fatalf("history %v", hist)
	}
	rec := e.do(t, "GET", "/api/fiscal/device/export/"+hist[0].File, nil, true)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("download: %d %v", rec.Code, rec.Header())
	}
	if c := e.do(t, "GET", "/api/fiscal/device/export/..%2f..%2fsigning_device_credential.json", nil, true).Code; c != 404 {
		t.Fatalf("path traversal: %d", c)
	}
	if c := e.do(t, "GET", "/api/fiscal/device/export/"+hist[0].File, nil, false).Code; c != 403 {
		t.Fatalf("plain HTTP over a LAN: %d", c)
	}
}

// Test 16: the card refuses a valid request (parameter_mismatch, the
// simulator's RefuseNext) -> class refused -> the guest answers cannot-sign ->
// the tender is refused (no sale, no payment, no outage marker, no failing
// stamp). The captured-card-leg reversal on cannot-sign is pinned by
// fiscal_sign_cannot_sign_test.go with the same wire answer.
func TestSigningDevice_CardRefusalIsCannotSignAndTenderRefused(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	e.installGuest(t)
	drivers.LastSimCard().RefuseNext()
	rec := e.sale(t)
	if countSales(t, e.dp) != 0 {
		t.Fatalf("a refused signing must not record the sale: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), html.EscapeString(en("pos.toast.fiscal_cannot_sign"))) {
		t.Fatalf("want the cannot-sign toast: %.400s", rec.Body.String())
	}
	if n := countAuditRows(t, e.dp, fiscalSignGapActionSigning); n != 0 {
		t.Fatalf("a refusal is not an outage: %d gap rows", n)
	}
	assertNoFailingSinceStamped(t, e.dp, "a refused request is not an outage")
}

// D8 (tester): hardware provider chosen, card never set up. In live mode
// (fiscal.system_of_record) the never-configured hard gate refuses before
// tender, with its own toast, no sale and no outage row.
func TestSigningDevice_LiveModeUnconfiguredCardRefusesBeforeTender(t *testing.T) {
	e := newSDEnv(t)
	e.installGuest(t)
	if st := signingdevice.Default().Status().State; st != signingdevice.StateNeedsSetup {
		t.Fatalf("fresh card state = %s", st)
	}
	allowRealSigning(t, e.dp)
	if err := e.dp.Settings.Set(context.Background(), fiscal.KeySystemOfRecord, "true"); err != nil {
		t.Fatal(err)
	}
	rec := e.sale(t)
	if countSales(t, e.dp) != 0 {
		t.Fatalf("a live sale on an unconfigured card must not complete: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), html.EscapeString(en("pos.toast.fiscal_never_configured"))) {
		t.Fatalf("want the never-configured toast: %.400s", rec.Body.String())
	}
	if n := countAuditRows(t, e.dp, fiscalSignGapActionSigning); n != 0 {
		t.Fatalf("a refusal before tender declares nothing: %d gap rows", n)
	}
}

// D8 (tester): in shadow mode the same sale proceeds unsigned and declares the
// gap, and the card page says so in words.
func TestSigningDevice_ShadowModeUnconfiguredCardProceedsAndSaysSo(t *testing.T) {
	e := newSDEnv(t)
	e.installGuest(t)
	e.seedOwners(t)
	rec := e.sale(t)
	if rec.Code != 200 || countSales(t, e.dp) != 1 {
		t.Fatalf("shadow mode must proceed: %d %s", rec.Code, rec.Body.String())
	}
	if n := countAuditRows(t, e.dp, fiscalSignGapActionSigning); n != 1 {
		t.Fatalf("an unsigned shadow sale declares its gap, got %d rows", n)
	}
	page := e.do(t, "GET", "/ui/fiscal/device", nil, true)
	if page.Code != 200 || !strings.Contains(page.Body.String(), html.EscapeString(en("fiscal.device.shadow.unsigned_until_setup"))) {
		t.Fatalf("the card page must say sales go unsigned until set-up: %d %.600s", page.Code, page.Body.String())
	}
	allowRealSigning(t, e.dp)
	if err := e.dp.Settings.Set(context.Background(), fiscal.KeySystemOfRecord, "true"); err != nil {
		t.Fatal(err)
	}
	page = e.do(t, "GET", "/ui/fiscal/device", nil, true)
	if strings.Contains(page.Body.String(), html.EscapeString(en("fiscal.device.shadow.unsigned_until_setup"))) {
		t.Fatal("live mode refuses the sale; the page must not claim it goes through")
	}
}

// D12 (tester): the dev-only control endpoint drives the simulated card's
// states from the running till; it answers only on loopback.
func TestSigningDevice_SimulatorControlEndpointDrivesCardStates(t *testing.T) {
	e := newSDEnv(t)
	if _, rec := e.runWizard(t); rec.Code != 200 {
		t.Fatalf("wizard: %d", rec.Code)
	}
	ctx := context.Background()
	state := func() signingdevice.State {
		signingdevice.Default().Refresh(ctx)
		return signingdevice.Default().Status().State
	}
	step := func(action string, want signingdevice.State) {
		t.Helper()
		if rec := e.do(t, "POST", "/api/dev/tse-sim/"+action, url.Values{}, true); rec.Code != http.StatusNoContent {
			t.Fatalf("%s: %d", action, rec.Code)
		}
		if got := state(); got != want {
			t.Fatalf("after %s the state is %s, want %s", action, got, want)
		}
	}
	step("remove_card", signingdevice.StateNoCard)
	step("insert_card", signingdevice.StateReady)
	step("fill_storage", signingdevice.StateFull)
	if rec := e.do(t, "POST", "/api/dev/tse-sim/remove_card", url.Values{}, false); rec.Code != http.StatusNotFound {
		t.Fatalf("a non-loopback caller must not reach the control endpoint: %d", rec.Code)
	}
	if rec := e.do(t, "POST", "/api/dev/tse-sim/nonsense", url.Values{}, true); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown action: %d", rec.Code)
	}
}

// The card page links to the Fiscal / TSE provider page only where that page
// answers (a signing add-on is enabled, or a provider is already chosen), so
// the link never leads to the "not available" refusal.
func TestFiscalDevicePage_ProviderLinkOnlyWhereThePageAnswers(t *testing.T) {
	e := newSDEnv(t)
	e.seedOwners(t)
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	const link = `href="/ui/settings/fiscal-provider"`
	page := e.do(t, "GET", "/ui/fiscal/device", nil, true)
	if page.Code != 200 {
		t.Fatalf("card page = %d", page.Code)
	}
	if strings.Contains(page.Body.String(), link) {
		t.Fatal("no signing add-on and no provider chosen: the card page must not link to the provider page")
	}
	seedFiscalSignPluginRows(t, e.dp, "com.test.signer", true)
	if !strings.Contains(e.do(t, "GET", "/ui/fiscal/device", nil, true).Body.String(), link) {
		t.Fatal("with an enabled signing add-on the card page links to the provider page")
	}
}
