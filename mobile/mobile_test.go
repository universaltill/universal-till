package mobile

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate"
	"github.com/universaltill/universal-till/internal/androidupdate/apkprefetch"
	"github.com/universaltill/universal-till/internal/bluetooth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/credheal"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/lanandroid"
	"github.com/universaltill/universal-till/internal/listenport"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/procrestart"
	"github.com/universaltill/universal-till/internal/recovery"
)

// mobileTestEnv points the till at an isolated temp data dir and disables
// auth (no PIN session needed to hit /healthz) for every test in this file —
// mirrors how other live-verification runs in this repo set up a throwaway
// till instance.
// Plain t.TempDir() is safe here: app.Run now joins every background
// goroutine it starts (directly or via server.Start) before returning, so by
// the time Stop() returns (it blocks on app.Run's return), nothing is still
// writing into the data dir. Before that fix, a straggler could still be
// mid-write for a moment after Stop() returned, and t.TempDir()'s own
// RemoveAll cleanup raced it, flaking with "TempDir RemoveAll cleanup:
// directory not empty" (main CI 2026-07-30, run 30531313594) — worked around
// there with a manual dir + retrying removal. That workaround is gone. NOTE:
// this is a regression canary, not a proof by itself — it only ever caught
// the bug as a rare, timing-dependent CI flake (a clean local run here proves
// nothing on its own; internal/app and internal/server carry the actual
// deterministic join tests). Cleanup order (LIFO): Stop runs first, then
// t.TempDir()'s own (single-attempt) removal.
// The host running the tests is not Android; the Android LAN rules
// (ADR-0228) are on for these tests and switched off per test where the
// iOS/other-platform behaviour is the subject.
func init() { androidRules = func() bool { return true } }

func mobileTestEnv(t *testing.T) string {
	t.Helper()
	// ut-docs#1239: Start may export TMPDIR into a test's (later-deleted)
	// dataDir on machines where TMPDIR isn't set — e.g. ubuntu CI runners;
	// macOS always sets it. A stale export poisons os.TempDir() for the
	// whole process, so every later t.TempDir() call — including the ones
	// below — fails with ENOENT before the test body even runs. Clear a
	// dangling TMPDIR first (so t.TempDir() resolves somewhere real), then
	// pin a per-test one so Start's own-export branch only runs in the
	// tests that opt in by re-clearing it.
	if cur := os.Getenv("TMPDIR"); cur != "" {
		if _, err := os.Stat(cur); err != nil {
			t.Setenv("TMPDIR", "")
		}
	}
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("UT_AUTH", "off")
	t.Setenv("UT_ENV_FILE", t.TempDir()+"/does-not-exist.env") // don't pick up a stray local pos.env
	dataDir := t.TempDir()
	// ut-docs#2722: Start now prefers a stable port (listenport.DefaultPort,
	// 8080) instead of an ephemeral one. Point this test's default at a
	// port that is free right now, so tests never grab 8080 (other tills
	// and worktrees on this machine use it) and never depend on it.
	free, err := freePort()
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	prev := defaultListenPort
	defaultListenPort, _ = strconv.Atoi(free)
	t.Cleanup(func() { defaultListenPort = prev })
	t.Cleanup(Stop)
	return dataDir
}

func TestStartAndStop_RealServerBoots(t *testing.T) {
	dataDir := mobileTestEnv(t)

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if addr == "" {
		t.Fatal("expected a non-empty address")
	}
	if !IsRunning() {
		t.Fatal("expected IsRunning() to be true after a successful Start")
	}

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", resp.StatusCode)
	}

	// Stop() blocks until the server has FULLY torn down (not just until
	// the shutdown signal was sent) — so a single check right after it
	// returns is deterministic, not a race against an async shutdown.
	Stop()
	if IsRunning() {
		t.Fatal("expected IsRunning() to be false after Stop")
	}
	if _, err := http.Get("http://" + addr + "/healthz"); err == nil {
		t.Fatalf("server at %s still answering immediately after Stop returned", addr)
	}
}

func TestStart_IdempotentWhileRunning(t *testing.T) {
	dataDir := mobileTestEnv(t)

	addr1, err := Start(dataDir)
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}

	// A second Start call with the SAME dataDir while already running must
	// NOT try to boot a second server (which would fail: the first already
	// holds the DB and whatever port it bound) — it should just hand back
	// the same address.
	addr2, err := Start(dataDir)
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if addr1 != addr2 {
		t.Fatalf("second Start returned %q, want the same address %q", addr2, addr1)
	}
}

func TestStart_DifferentDataDirWhileRunningErrors(t *testing.T) {
	dataDir := mobileTestEnv(t)

	if _, err := Start(dataDir); err != nil {
		t.Fatalf("first Start: %v", err)
	}

	// A second Start with a DIFFERENT dataDir while already running must
	// fail loudly, not silently ignore the request and keep serving the
	// first dataDir under a caller's mistaken belief it switched. (This
	// other dir sees no live server write, so an inline t.TempDir is fine.)
	if _, err := Start(t.TempDir()); err == nil {
		t.Fatal("expected Start against a different dataDir while running to error")
	}
}

func TestStart_FastFailWhenServerDiesImmediately(t *testing.T) {
	_ = mobileTestEnv(t) // Start below never boots a server; env setup only

	// A regular FILE where the data dir should be a directory makes
	// db.Open fail immediately (DBPath = filepath.Join(dataDir,
	// "unitill-pos.db") can never be created under a non-directory) —
	// exercises waitUntilReady's fast-fail path (app.Run's goroutine
	// returns an error before the /healthz poll ever succeeds) rather
	// than waiting out the full 10s timeout.
	notADir := filepath.Join(t.TempDir(), "this-is-a-file")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed a non-directory dataDir: %v", err)
	}

	_, err := Start(notADir)
	if err == nil {
		t.Fatal("expected Start to fail fast when the server can't open its database")
	}
	if IsRunning() {
		t.Fatal("expected IsRunning() to be false after a failed Start")
	}
}

// A panic inside app.Run must not kill the process (a gomobile host would
// take the whole Android app with it, unredacted) and must still close
// done, so Start fails fast instead of hanging (ut-docs#3313).
func TestStart_PanicInRunIsRecoveredAndClosesDone(t *testing.T) {
	dataDir := mobileTestEnv(t)
	orig := runApp
	runApp = func(context.Context) error { panic("boom from app.Run") }
	t.Cleanup(func() { runApp = orig })

	errCh := make(chan error, 1)
	go func() {
		_, err := Start(dataDir)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "exited before becoming ready") {
			t.Fatalf("Start error = %v, want \"exited before becoming ready\"", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start hung: done was not closed after a panic in app.Run")
	}
	if IsRunning() {
		t.Fatal("IsRunning() must be false after the server panicked")
	}
}

// A server that dies on its own (e.g. a listener error) without Stop()
// ever being called must not leave IsRunning()/Start() reporting stale
// success — this is the "abandoned runErrCh" gap flagged in code review:
// cancelling the instance's own context directly (as a real crash would,
// from the caller's point of view) simulates that, without needing to
// engineer an actual server-internal failure.
func TestIsRunning_DetectsServerDiedWithoutStop(t *testing.T) {
	dataDir := mobileTestEnv(t)

	if _, err := Start(dataDir); err != nil {
		t.Fatalf("Start: %v", err)
	}

	mu.Lock()
	died := inst
	mu.Unlock()
	died.cancel()
	<-died.done // wait for the real teardown, same as Stop() would

	if IsRunning() {
		t.Fatal("expected IsRunning() to detect the dead instance and report false")
	}

	// A subsequent Start with the same dataDir must actually restart the
	// server, not return the old (now-dead) address as if nothing happened.
	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start after an unobserved crash: %v", err)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz on the restarted server: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", resp.StatusCode)
	}
}

// ADR-0228 Decision 2 (ut-docs#7327, supersedes the unconditional 0.0.0.0 bind
// of ut-docs#1256): OFF is the default and binds loopback only, so nothing
// off-device can open a socket. The address Start hands the native shell is
// the loopback view either way.
func TestStart_DefaultOffBindsLoopbackOnlyAndAlwaysGates(t *testing.T) {
	dataDir := mobileTestEnv(t)
	t.Setenv("UT_LISTEN_ADDR", "")
	t.Setenv("UT_LAN_GATE", "")

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("Start returned %q (%v), want the loopback 127.0.0.1 the WebView loads", addr, err)
	}
	listenHost, listenPort, err := net.SplitHostPort(os.Getenv("UT_LISTEN_ADDR"))
	if err != nil {
		t.Fatalf("UT_LISTEN_ADDR = %q: %v", os.Getenv("UT_LISTEN_ADDR"), err)
	}
	if listenHost != "127.0.0.1" {
		t.Fatalf("UT_LISTEN_ADDR host = %q, want loopback while the LAN setting is OFF", listenHost)
	}
	if listenPort != port {
		t.Fatalf("UT_LISTEN_ADDR port = %q, want %q", listenPort, port)
	}
	if os.Getenv("UT_LAN_GATE") != "1" {
		t.Fatal("the connection gate must be installed on every Android start, ON or OFF")
	}
	if !lanandroid.Enabled() || lanandroid.BoundOpen() {
		t.Fatalf("Android rules enabled=%v boundOpen=%v, want true,false", lanandroid.Enabled(), lanandroid.BoundOpen())
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	// Nothing answers on this host's other interfaces.
	for _, ip := range nonLoopbackIPv4s(t) {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), port), time.Second)
		if err == nil {
			c.Close()
			t.Fatalf("port %s answers on %s while the setting is OFF", port, ip)
		}
	}
}

func TestListenHost_MarkerDecidesTheBind(t *testing.T) {
	dir := t.TempDir()
	if got := listenHost(dir); got != "127.0.0.1" {
		t.Fatalf("marker absent: %q, want loopback", got)
	}
	if err := lanandroid.SetMarker(dir, true); err != nil {
		t.Fatal(err)
	}
	if got := listenHost(dir); got != "0.0.0.0" {
		t.Fatalf("marker present: %q, want 0.0.0.0", got)
	}
	// Unreadable: a directory where the marker should be.
	bad := t.TempDir()
	if err := os.Mkdir(filepath.Join(bad, lanandroid.MarkerName), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := listenHost(bad); got != "127.0.0.1" {
		t.Fatalf("unreadable marker: %q, want loopback", got)
	}
}

// With the marker present the server binds every interface (the database
// half of ON is checked by the till once it is open, ADR-0228 Decision 2).
func TestStart_MarkerBindsAllInterfaces(t *testing.T) {
	dataDir := mobileTestEnv(t)
	t.Setenv("UT_LISTEN_ADDR", "")
	if err := lanandroid.SetMarker(dataDir, true); err != nil {
		t.Fatal(err)
	}
	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, port, _ := net.SplitHostPort(addr)
	if got := os.Getenv("UT_LISTEN_ADDR"); got != "0.0.0.0:"+port {
		t.Fatalf("UT_LISTEN_ADDR = %q, want 0.0.0.0:%s", got, port)
	}
	if !lanandroid.BoundOpen() {
		t.Fatal("BoundOpen must report the all-interfaces bind")
	}
}

// nonLoopbackIPv4s mirrors internal/discovery.localIPs's interface walk
// (minus its loopback fallback) — the addresses a LAN peer would reach
// this host on. Down and point-to-point interfaces (VPN utun tunnels) are
// skipped: dialling their own address from this host times out.
func nonLoopbackIPv4s(t *testing.T) []net.IP {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("net.Interfaces: %v", err)
	}
	var ips []net.IP
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.IsLoopback() || ipNet.IP.To4() == nil {
				continue
			}
			ips = append(ips, ipNet.IP)
		}
	}
	return ips
}

// stubBluetoothBridge is the smallest possible BluetoothBridge — a
// stand-in for the Kotlin implementation ut-docs#1731 will supply. It
// implements BluetoothBridge (this package) structurally, which — since
// BluetoothBridge and bluetooth.AndroidBridge are kept identical on purpose
// (see BluetoothBridge's own doc comment) — also satisfies
// bluetooth.AndroidBridge with no adapter, exactly what SetBluetoothBridge
// relies on below. This test only needs to prove the setter reaches
// internal/bluetooth's registration; the bridge's own forwarding/decoding
// behaviour is covered in internal/bluetooth/android_bridge_test.go.
type stubBluetoothBridge struct{ listCalls int }

func (s *stubBluetoothBridge) ListDevices() (string, error) { s.listCalls++; return "[]", nil }
func (s *stubBluetoothBridge) Scan(int64) (string, error)   { return "[]", nil }
func (s *stubBluetoothBridge) Pair(string) error            { return nil }
func (s *stubBluetoothBridge) Forget(string) error          { return nil }

// ADR-0080 / ut-docs#1721: SetBluetoothBridge is the one Kotlin → Go entry
// point that registers Android's Bluetooth stack with internal/bluetooth.
// It must actually reach bluetooth.SetAndroidBridge — a stub setter that
// gomobile binds but that drops the value on the floor would compile,
// bind, and silently leave Android on ErrUnsupportedPlatform forever.
func TestSetBluetoothBridge_RegistersWithBluetoothPackage(t *testing.T) {
	if got := bluetooth.RegisteredAndroidBridge(); got != nil {
		t.Fatalf("a bridge is already registered before this test ran: %#v", got)
	}
	stub := &stubBluetoothBridge{}
	SetBluetoothBridge(stub)
	t.Cleanup(func() { SetBluetoothBridge(nil) })

	got := bluetooth.RegisteredAndroidBridge()
	if got != bluetooth.AndroidBridge(stub) {
		t.Fatalf("bluetooth.RegisteredAndroidBridge() = %#v, want the stub passed to SetBluetoothBridge", got)
	}
	// It's the same object, not a copy or a wrapper: a call through the
	// registered bridge lands on the stub.
	if _, err := got.ListDevices(); err != nil {
		t.Fatalf("ListDevices via the registered bridge: %v", err)
	}
	if stub.listCalls != 1 {
		t.Fatalf("stub ListDevices calls = %d, want 1", stub.listCalls)
	}

	// And clearing it restores the pre-ADR-0080 default (no bridge).
	SetBluetoothBridge(nil)
	if got := bluetooth.RegisteredAndroidBridge(); got != nil {
		t.Fatalf("after SetBluetoothBridge(nil): RegisteredAndroidBridge() = %#v, want nil", got)
	}
}

func TestStop_SafeWhenNotRunning(t *testing.T) {
	_ = mobileTestEnv(t)
	Stop() // must not panic
	if IsRunning() {
		t.Fatal("IsRunning() should be false when Start was never called")
	}
}

// ut-docs#1239: on Android TMPDIR is unset and Go's os.TempDir() fallback
// is unwritable for an app uid, so anything spilling to temp files (SQLite
// VACUUM/backup, os.CreateTemp) dies with an I/O error. Start must give the
// process a writable temp dir inside its own sandbox — unless the host
// already configured one, which it must respect.
func TestStart_SetsWritableTMPDIRWhenUnset(t *testing.T) {
	dataDir := mobileTestEnv(t)
	t.Setenv("TMPDIR", "") // simulate Android: no temp dir configured

	if _, err := Start(dataDir); err != nil {
		t.Fatalf("Start: %v", err)
	}

	got := os.Getenv("TMPDIR")
	want := filepath.Join(dataDir, "tmp")
	if got != want {
		t.Fatalf("TMPDIR = %q, want %q", got, want)
	}
	f, err := os.CreateTemp("", "probe-*")
	if err != nil {
		t.Fatalf("os.CreateTemp in the exported TMPDIR: %v", err)
	}
	f.Close()
	os.Remove(f.Name())
}

// The counterpart guard: a host-configured TMPDIR is never overridden.
func TestStart_RespectsExistingTMPDIR(t *testing.T) {
	dataDir := mobileTestEnv(t)
	preset := t.TempDir()
	t.Setenv("TMPDIR", preset)

	if _, err := Start(dataDir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := os.Getenv("TMPDIR"); got != preset {
		t.Fatalf("TMPDIR = %q, want the preset %q left untouched", got, preset)
	}
}

// Review follow-up on ut-docs#1239: a TMPDIR pointing at a directory that
// no longer exists (a prior Start's own export after its dataDir was
// removed, or a host that rotated its dirs) must be treated as unset and
// re-exported — leaving it dangling reproduces exactly the ENOENT failure
// class the export exists to remove.
func TestStart_ReplacesStaleTMPDIR(t *testing.T) {
	dataDir := mobileTestEnv(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "deleted", "gone"))

	if _, err := Start(dataDir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got, want := os.Getenv("TMPDIR"), filepath.Join(dataDir, "tmp"); got != want {
		t.Fatalf("TMPDIR = %q, want the fresh export %q", got, want)
	}
}

// ut-docs#1437: waitUntilReady's job is not "is the till healthy" — it's
// "is a listener up that the operator can act on", and recovery mode
// (internal/recovery.Serve) answers /healthz 503 by design for the entire
// time it's serving (ut-docs#1437/#1438's healthy-vs-unhealthy contract).
// Before this fix, waitUntilReady only accepted a 200 — a real boot-failure
// recovery mode on Android timed out after 30s ("mobile: server did not
// become ready within 30s") and the WebView never navigated, leaving the
// operator looking at a white page instead of the recovery screen with its
// reference code, Retry and safe-mode buttons.
func TestWaitUntilReady_RecoveryModeWithHeaderIsReady(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(recovery.HeaderMode, recovery.ModeRecovery)
		http.Error(w, "recovery mode", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	inst := &instance{done: make(chan struct{})}
	if err := waitUntilReady(strings.TrimPrefix(srv.URL, "http://"), 2*time.Second, inst); err != nil {
		t.Fatalf("waitUntilReady against a 503 recovery-mode response with %s: %s: %v", recovery.HeaderMode, recovery.ModeRecovery, err)
	}
}

// A bare 503 (no recovery-mode header — e.g. some other unhealthy state, or
// a future handler that doesn't set it) must NOT be treated as ready: it
// keeps polling until the timeout, same as before this change.
func TestWaitUntilReady_BareUnhealthy503KeepsPollingUntilTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	inst := &instance{done: make(chan struct{})}
	err := waitUntilReady(strings.TrimPrefix(srv.URL, "http://"), 700*time.Millisecond, inst)
	if err == nil {
		t.Fatal("expected waitUntilReady to time out against a bare 503 with no recovery-mode header")
	}
	if !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("error = %q, want it to mention %q", err.Error(), "did not become ready")
	}
}

// The existing, unchanged case: a healthy 200 is ready regardless of any
// header.
func TestWaitUntilReady_Healthy200IsReady(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	inst := &instance{done: make(chan struct{}), bound: make(chan bindReport, 1)}
	inst.bound <- bindReport{addr: srv.Listener.Addr().String()}
	if err := waitUntilReady(strings.TrimPrefix(srv.URL, "http://"), 2*time.Second, inst); err != nil {
		t.Fatalf("waitUntilReady against a healthy 200: %v", err)
	}
}

// ut-docs#3290 review: our server reports its bind before it serves, so a
// 200 with no bind report yet came from whatever holds the port. It must not
// count as ready — the till would persist and hand the WebView a stranger's
// address.
func TestWaitUntilReady_200WithoutABindReportIsNotReady(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	inst := &instance{done: make(chan struct{}), bound: make(chan bindReport, 1)}
	if err := waitUntilReady(strings.TrimPrefix(srv.URL, "http://"), 700*time.Millisecond, inst); err == nil {
		t.Fatal("a 200 with no bind report was treated as ready")
	}
}

// End-to-end: internal/app.Run's real boot-failure recovery mode, driven
// through mobile.Start, must return a usable address instead of timing out
// — this is the actual ut-docs#1437 regression, not just the unit-level
// waitUntilReady behavior above. Records a migration number from a
// newer app in the ledger so db.Open fails at boot with a real, reproducible
// error — internal/app's boot loop classifies that as recoverable (internal/recovery.Classify)
// and enters recovery mode instead of exiting.
func TestStart_BootFailureServesRecoveryModeInsteadOfTimingOut(t *testing.T) {
	dataDir := mobileTestEnv(t)
	dbPath := filepath.Join(dataDir, "unitill-pos.db")

	// A real, fully-migrated database first — db.Open records the ledger
	// this test then corrupts.
	seed, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("seed Open: %v", err)
	}
	// ADR-0257: a ledger that drifted from this build is now repaired by the
	// till itself (migrate on a copy), so it no longer reaches recovery mode.
	// A database written by a NEWER app still does: the app cannot open it.
	var maxVersion int
	if err := seed.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&maxVersion); err != nil {
		t.Fatalf("read the ledger: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO schema_migrations(version, name, checksum) VALUES (?, ?, ?)`, maxVersion+1, "future.sql", "x"); err != nil {
		t.Fatalf("record a migration from a newer app: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed: %v", err)
	}

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v (recovery mode should make this succeed, not time out or error)", err)
	}
	if addr == "" {
		t.Fatal("expected a non-empty address even though boot failed into recovery mode")
	}

	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("/healthz status = %d, want %d (recovery mode)\nbody: %s", resp.StatusCode, http.StatusServiceUnavailable, body)
	}
	if got := resp.Header.Get(recovery.HeaderMode); got != recovery.ModeRecovery {
		t.Fatalf("/healthz %s header = %q, want %q", recovery.HeaderMode, got, recovery.ModeRecovery)
	}

	pageResp, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	pageBody, _ := io.ReadAll(pageResp.Body)
	pageResp.Body.Close()
	page := string(pageBody)
	// data-testid="recovery-status" is the recovery page's own stable,
	// non-i18n-translated anchor (internal/recovery/templates/recovery.html;
	// the Retry button is gone, ADR-0257) — asserting on it proves the
	// recovery SCREEN rendered, not just some other 200/503 page.
	if !strings.Contains(page, `data-testid="recovery-status"`) {
		t.Fatalf("GET / did not render the recovery page (missing recovery-status)\nbody: %s", page)
	}

	Stop()
	if IsRunning() {
		t.Fatal("expected IsRunning() to be false after Stop")
	}
}

// ut-docs#2722: an Android main till used to pick a fresh ephemeral port on
// every launch, stranding every paired replica. Start must persist the port
// it served on and come back on the SAME port next launch.
func TestStart_PersistsPortAndReusesItNextLaunch(t *testing.T) {
	dataDir := mobileTestEnv(t)

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, port, _ := net.SplitHostPort(addr)
	if want := strconv.Itoa(defaultListenPort); port != want {
		t.Fatalf("first launch served on %s, want the default %s (free, so no fallback)", port, want)
	}
	if got := listenport.Saved(dataDir); strconv.Itoa(got) != port {
		t.Fatalf("persisted port = %d, want %s", got, port)
	}

	Stop()
	// A different default next time proves the second launch reads the
	// persisted value rather than just recomputing the same default.
	defaultListenPort++
	addr2, err := Start(dataDir)
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if _, port2, _ := net.SplitHostPort(addr2); port2 != port {
		t.Fatalf("second launch served on %s, want the persisted %s", port2, port)
	}
}

func TestStart_PersistedPortBusy_FallsBackAndPersistsTheNewOne(t *testing.T) {
	dataDir := mobileTestEnv(t)
	holder, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("hold a port: %v", err)
	}
	defer holder.Close()
	_, heldStr, _ := net.SplitHostPort(holder.Addr().String())
	held, _ := strconv.Atoi(heldStr)
	if err := listenport.Save(dataDir, held); err != nil {
		t.Fatal(err)
	}

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	if port == held {
		t.Fatalf("served on the busy port %d", held)
	}
	if got := listenport.Saved(dataDir); got != port {
		t.Fatalf("persisted port = %d, want the fallback %d actually served on", got, port)
	}
}

// ut-docs#3220: on iOS/Android "Restart now" (after joining a shop, or after
// staging a backup restore) must really restart the till in-process — the
// re-exec procrestart uses on desktop can't work inside an app. The mobile
// package registers its restarter at init, so procrestart must report the
// restart as supported, and a Restart() must bring the server back on the
// SAME address with the staged snapshot applied (the joined shop's data is
// there), exactly what the WebView's /healthz poll then reloads into.
func TestProcrestart_RestartsInProcessAndAppliesStagedRestore(t *testing.T) {
	dataDir := mobileTestEnv(t)
	dbPath := filepath.Join(dataDir, "unitill-pos.db")
	t.Setenv("UT_DB_PATH", dbPath)
	// InProcess, not just Supported: Supported is true on linux anyway, and
	// without the registration Restart would really re-exec the test binary.
	if !procrestart.InProcess() || !procrestart.Supported() {
		t.Fatal("the mobile package did not register its in-process restarter with procrestart")
	}

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// The "joined shop": a separate database carrying a marker setting,
	// staged the way completeJoin stages a primary's snapshot.
	snapPath := filepath.Join(t.TempDir(), "joined.db")
	snap, err := db.Open(snapPath)
	if err != nil {
		t.Fatalf("open snapshot db: %v", err)
	}
	if err := data.NewSettingsRepo(snap.DB).Set(context.Background(), "test.joined_marker", "joined-shop"); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}
	snap.Close()
	f, err := os.Open(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.StageRestoreFromReader(dbPath, f); err != nil {
		t.Fatalf("stage restore: %v", err)
	}
	f.Close()
	if !db.PendingRestore(dbPath) {
		t.Fatal("restore not staged")
	}

	procrestart.Restart()

	// The staged file is consumed only by a fresh startup; then the server
	// must answer again on the same address.
	deadline := time.Now().Add(60 * time.Second)
	client := &http.Client{Timeout: time.Second}
	for {
		if !db.PendingRestore(dbPath) && IsRunning() {
			if resp, err := client.Get("http://" + addr + "/healthz"); err == nil {
				ok := resp.StatusCode == http.StatusOK
				resp.Body.Close()
				if ok {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("till never came back on %s with the staged restore applied (pending=%v running=%v)",
				addr, db.PendingRestore(dbPath), IsRunning())
		}
		time.Sleep(100 * time.Millisecond)
	}

	Stop()
	restored, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen restored db: %v", err)
	}
	defer restored.Close()
	v, ok, err := data.NewSettingsRepo(restored.DB).Get(context.Background(), "test.joined_marker")
	if err != nil || !ok || v != "joined-shop" {
		t.Fatalf("after restart the joined shop's marker = %q (found=%v, err=%v), want joined-shop", v, ok, err)
	}
}

// A restart with no running server fails cleanly instead of starting one
// from nowhere.
func TestRestartInProcess_NotRunningErrors(t *testing.T) {
	mobileTestEnv(t)
	if err := restartInProcess(); err == nil {
		t.Fatal("restartInProcess with no server running returned nil")
	}
	if IsRunning() {
		t.Fatal("restartInProcess started a server although none was running")
	}
}

// Native callers must never race an in-process restart (review finding,
// ut-docs#3220): while it runs, IsRunning reports true (iOS's resume probe
// won't start a second restart), and Start/Stop wait for it to finish.
func TestRestartInProcess_NativeCallsWaitForIt(t *testing.T) {
	dataDir := mobileTestEnv(t)
	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- restartInProcess() }()
	// Catch the restart in flight.
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		inFlight := restarting != nil
		mu.Unlock()
		if inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("restart never observed in flight")
		}
		time.Sleep(time.Millisecond)
	}
	if !IsRunning() {
		t.Fatal("IsRunning() = false during an in-process restart; iOS would start a racing restart")
	}
	addr2, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start during restart: %v", err)
	}
	if addr2 != addr {
		t.Fatalf("Start during restart = %q, want the restarted server's %q", addr2, addr)
	}
	if err := <-done; err != nil {
		t.Fatalf("restartInProcess: %v", err)
	}
	if !IsRunning() {
		t.Fatal("server not running after the restart")
	}
}

// stealChosenPort makes afterPortChosen take each chosen port on every
// interface before app.Run binds it — the probe-then-bind gap ut-docs#3290
// found on main CI (another package's test took the port), and that another
// app can hit on a real phone. It steals the first `times` ports (-1 = all)
// and returns how many ports Start chose. With serveHTTP the thief answers
// every request 200 (header X-Foreign), like a stray local web server.
func stealChosenPort(t *testing.T, times int, serveHTTP bool) *int {
	t.Helper()
	chosen := 0
	var held []net.Listener
	afterPortChosen = func(port string) {
		chosen++
		if times >= 0 && chosen > times {
			return
		}
		ln, err := net.Listen("tcp", "0.0.0.0:"+port)
		if err != nil {
			t.Errorf("steal port %s: %v", port, err)
			return
		}
		held = append(held, ln)
		if serveHTTP {
			go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:errcheck // ends when ln closes
				w.Header().Set("X-Foreign", "1")
				w.WriteHeader(http.StatusOK)
			}))
		}
	}
	t.Cleanup(func() {
		afterPortChosen = func(string) {}
		for _, ln := range held {
			ln.Close()
		}
	})
	return &chosen
}

// keepMarker re-writes the ON marker before every bind attempt: the first
// attempt boots the till far enough to run its startup reconcile, which (no
// database value yet) correctly closes the marker again.
func keepMarker(t *testing.T, dataDir string) {
	t.Helper()
	inner := afterPortChosen
	afterPortChosen = func(port string) {
		if err := lanandroid.SetMarker(dataDir, true); err != nil {
			t.Errorf("marker: %v", err)
		}
		inner(port)
	}
}

func TestStart_PortTakenBeforeBind_RetriesOnAFreshPortAndPersistsIt(t *testing.T) {
	dataDir := mobileTestEnv(t)
	// These hold the port on every interface, so they exercise the ON bind (marker).
	if err := lanandroid.SetMarker(dataDir, true); err != nil {
		t.Fatal(err)
	}
	chosen := stealChosenPort(t, 1, false)
	keepMarker(t, dataDir)
	stolen := strconv.Itoa(defaultListenPort) // nothing persisted: the first choice is the default

	began := time.Now()
	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Fatalf("Start took %s: it waited on the stolen port instead of noticing the moved bind", took)
	}
	host, port, _ := net.SplitHostPort(addr)
	if host != "127.0.0.1" || port == stolen {
		t.Fatalf("Start returned %s, want 127.0.0.1 on a port other than the stolen %s", addr, stolen)
	}
	if *chosen != 2 {
		t.Fatalf("Start chose %d ports, want 2 (the stolen one, then one retry)", *chosen)
	}
	if got := listenport.Saved(dataDir); strconv.Itoa(got) != port {
		t.Fatalf("persisted port = %d, want %s, the port actually served on", got, port)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz on the returned address: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200", resp.StatusCode)
	}
}

func TestStart_PortTakenBeforeEveryBind_FailsFast(t *testing.T) {
	dataDir := mobileTestEnv(t)
	// These hold the port on every interface, so they exercise the ON bind (marker).
	if err := lanandroid.SetMarker(dataDir, true); err != nil {
		t.Fatal(err)
	}
	chosen := stealChosenPort(t, -1, false)
	keepMarker(t, dataDir)

	began := time.Now()
	addr, err := Start(dataDir)
	if err == nil {
		t.Fatalf("Start returned %s, want an error: every chosen port was taken", addr)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Fatalf("Start took %s to fail; it should give up as soon as each bind moves", took)
	}
	if *chosen != maxBindAttempts {
		t.Fatalf("Start chose %d ports, want %d attempts", *chosen, maxBindAttempts)
	}
	if !strings.Contains(err.Error(), "moved") {
		t.Fatalf("error %q should say the bind moved", err)
	}
	if got := listenport.Saved(dataDir); got != 0 {
		t.Fatalf("persisted port %d after a failed Start, want none", got)
	}
}

// ut-docs#3290 review: whatever took the port may answer /healthz 200 itself
// (another package's httptest server on CI, a local server on a phone).
// Start must still move to a fresh port, not return the stranger's address.
func TestStart_PortTakenByAnHTTPServer_RetriesInsteadOfTrustingIt(t *testing.T) {
	dataDir := mobileTestEnv(t)
	// These hold the port on every interface, so they exercise the ON bind (marker).
	if err := lanandroid.SetMarker(dataDir, true); err != nil {
		t.Fatal(err)
	}
	chosen := stealChosenPort(t, 1, true)
	keepMarker(t, dataDir)
	stolen := strconv.Itoa(defaultListenPort)

	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, port, _ := net.SplitHostPort(addr); port == stolen {
		t.Fatalf("Start returned the stolen port %s, answered by the port's other holder", stolen)
	}
	if *chosen != 2 {
		t.Fatalf("Start chose %d ports, want 2", *chosen)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	if resp.Header.Get("X-Foreign") != "" {
		t.Fatal("the returned address is served by the port's other holder, not the till")
	}
}

// DiscoveryBridge and discovery.NativeBridge must stay method-for-method
// identical (ut-docs#3218): SetDiscoveryBridge relies on structural
// conversion, and the Swift shell implements the gobind protocol of the
// former. Both directions, so a method added to either side alone fails here.
var (
	_ discovery.NativeBridge = DiscoveryBridge(nil)
	_ DiscoveryBridge        = discovery.NativeBridge(nil)
)

type stubDiscoveryBridge struct{ browsed string }

func (s *stubDiscoveryBridge) Browse(serviceType string, _ int64) string {
	s.browsed = serviceType
	return `{"entries":[{"name":"m","host":"192.168.1.136","port":8080,"txt":["id=main","name=Shop"]}],"error":""}`
}
func (s *stubDiscoveryBridge) Advertise(string, string, int64, string) string { return "" }
func (s *stubDiscoveryBridge) StopAdvertising()                               {}

func TestSetDiscoveryBridge_RoutesDiscoveryThroughIt(t *testing.T) {
	stub := &stubDiscoveryBridge{}
	SetDiscoveryBridge(stub)
	t.Cleanup(func() { SetDiscoveryBridge(nil) })

	got, err := discovery.Browse(context.Background(), time.Second)
	if err != nil {
		t.Fatalf("discovery.Browse: %v", err)
	}
	if stub.browsed != discovery.ServiceName || len(got) != 1 || got[0].TillID != "main" {
		t.Fatalf("Browse = %+v (bridge asked for %q); want the bridge's one till", got, stub.browsed)
	}
}

type stubKioskBridge struct{ calls int }

func (s *stubKioskBridge) ReleaseKiosk() error { s.calls++; return nil }

// ut-docs#3466 (ADR-0142 D3): MainActivity registers its gomobile
// KioskBridge in onResume and clears it (null) in onPause. The registered
// object is what AndroidNativeWindowController.ReleaseKiosk reaches through
// internal/kiosk — the same object, not a wrapper.
func TestSetKioskBridge_RegistersWithKioskPackage(t *testing.T) {
	t.Cleanup(func() { SetKioskBridge(nil) })
	stub := &stubKioskBridge{}
	SetKioskBridge(stub)
	got := kiosk.RegisteredBridge()
	if got != kiosk.Bridge(stub) {
		t.Fatalf("kiosk.RegisteredBridge() = %#v, want the stub", got)
	}
	if err := got.ReleaseKiosk(); err != nil || stub.calls != 1 {
		t.Fatalf("ReleaseKiosk via the registered bridge: %v, calls=%d", err, stub.calls)
	}
	SetKioskBridge(nil)
	if got := kiosk.RegisteredBridge(); got != nil {
		t.Fatalf("after SetKioskBridge(nil): %#v, want nil", got)
	}
}

// ADR-0142 D5: native code pushes the pin state on every engage/release.
func TestSetKioskPinned_ForwardsToKioskPackage(t *testing.T) {
	t.Cleanup(func() { SetKioskPinned(false) })
	SetKioskPinned(true)
	if !kiosk.KioskPinned() {
		t.Fatal("kiosk.KioskPinned() = false after SetKioskPinned(true)")
	}
	SetKioskPinned(false)
	if kiosk.KioskPinned() {
		t.Fatal("kiosk.KioskPinned() = true after SetKioskPinned(false)")
	}
}

// ut-docs#5446: MainActivity reports an in-app update refusal (class only)
// and a later accepted APK, through two string/no-arg exports.
func TestReportAndroidUpdateRefused_ForwardsToPackage(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(func() { ReportAndroidUpdateAccepted(); logging.ResetRecent() })
	ReportAndroidUpdateRefused("signer_not_pinned")
	if !logging.HasOpenProblem(androidupdate.ProblemKeyRefused) {
		t.Fatal("no open problem after ReportAndroidUpdateRefused")
	}
	ReportAndroidUpdateAccepted()
	if logging.HasOpenProblem(androidupdate.ProblemKeyRefused) {
		t.Fatal("problem still open after ReportAndroidUpdateAccepted")
	}
}

// TapToPayBridge and devicepay.Bridge must stay method-for-method identical
// (ut-docs#3049): SetTapToPayBridge relies on structural conversion, and the
// Swift shell implements the gobind protocol of the former. Both
// directions, so a method added to either side alone fails here.
var (
	_ devicepay.Bridge = TapToPayBridge(nil)
	_ TapToPayBridge   = devicepay.Bridge(nil)
)

type stubTapToPayBridge struct{ collects int }

func (s *stubTapToPayBridge) Capabilities() string {
	return `{"tap_to_pay":{"stripe":{"ready":true,"state":"ready","progress":100}}}`
}
func (s *stubTapToPayBridge) Collect(string) string {
	s.collects++
	return `{"status":"approved","provider_txn_id":"pi_1"}`
}
func (s *stubTapToPayBridge) Cancel(string)               {}
func (s *stubTapToPayBridge) Setup(string) string         { return `{"ok":true}` }
func (s *stubTapToPayBridge) ShowEducation(string) string { return `{"ok":true}` }

// allowTestProvider registers the plugin-derived provider allow-list devicepay
// now asks (core names no provider; owner ruling 2026-12-16) for these tests.
func allowTestProvider(t *testing.T) {
	t.Helper()
	devicepay.SetProviderSource(func(p string) bool { return p == "stripe" })
	paybroker.SetProviderSource(func(p string) bool { return p == "stripe" })
	t.Cleanup(func() { devicepay.SetProviderSource(nil); paybroker.SetProviderSource(nil) })
}

// The Swift shell registers on .active and clears (nil) on .background; the
// registered object is what devicepay.Collect reaches — not a wrapper.
func TestSetTapToPayBridge_RegistersWithDevicepay(t *testing.T) {
	allowTestProvider(t)
	t.Cleanup(func() { SetTapToPayBridge(nil) })
	stub := &stubTapToPayBridge{}
	SetTapToPayBridge(stub)
	if got := devicepay.RegisteredBridge(); got != devicepay.Bridge(stub) {
		t.Fatalf("devicepay.RegisteredBridge() = %#v, want the stub", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res := devicepay.Collect(ctx, devicepay.Request{Provider: "stripe", AmountMinor: 100, Currency: "gbp", IdempotencyKey: "k"})
	if res.Status != devicepay.StatusApproved || stub.collects != 1 {
		t.Fatalf("Collect via the registered bridge = %+v (collects %d)", res, stub.collects)
	}
	SetTapToPayBridge(nil)
	if got := devicepay.RegisteredBridge(); got != nil {
		t.Fatalf("after SetTapToPayBridge(nil): %#v, want nil", got)
	}
}

// TapToPayCloud is paybroker.Call for Swift: the body passes through, and
// failures come back as a stable code string Swift maps to a reason.
func TestTapToPayCloud(t *testing.T) {
	allowTestProvider(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/payments/stripe/connection_token":
			_, _ = io.WriteString(w, `{"secret":"pst_1"}`)
		default:
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"not_onboarded"}}`)
		}
	}))
	defer srv.Close()
	paybroker.SetTargetResolver(func(context.Context) (paybroker.Target, bool) {
		return paybroker.Target{BaseURL: srv.URL, Bearer: "cred"}, true
	})
	t.Cleanup(func() { paybroker.SetTargetResolver(nil) })

	out, err := TapToPayCloud("stripe", "connection_token", "{}")
	if err != nil || out != `{"secret":"pst_1"}` {
		t.Fatalf("TapToPayCloud = %q, %v", out, err)
	}
	paybroker.SetAttemptLookup(func(_ context.Context, key string) (paybroker.AttemptView, bool) {
		return paybroker.AttemptView{Key: "k1", Provider: "stripe", AmountMinor: 500, Currency: "gbp", Pending: key == "k1"}, key == "k1"
	})
	t.Cleanup(func() { paybroker.SetAttemptLookup(nil) })
	create := `{"idempotency_key":"k1","amount_minor":500,"currency":"gbp"}`
	cases := []struct{ provider, op, body, want string }{
		{"stripe", "session_create", create, "not_onboarded"},
		{"stripe", "session_create", `{"idempotency_key":"k1","amount_minor":999,"currency":"gbp"}`, "no_attempt"},
		{"stripe", "payouts", "{}", "op_not_allowed"},
		{"stripe", "refund", `{"payment_intent_id":"pi_1","amount_minor":5}`, "op_not_allowed"},
	}
	for _, c := range cases {
		if _, err := TapToPayCloud(c.provider, c.op, c.body); err == nil || err.Error() != c.want {
			t.Fatalf("TapToPayCloud(%s/%s) err = %v, want %q", c.provider, c.op, err, c.want)
		}
	}
	paybroker.SetTargetResolver(nil)
	if _, err := TapToPayCloud("stripe", "connection_token", "{}"); err == nil || err.Error() != "not_enrolled" {
		t.Fatalf("unenrolled err = %v, want not_enrolled", err)
	}
}

// TapToPayResolver and devicepay.Resolver stay identical in both directions.
var (
	_ devicepay.Resolver = TapToPayResolver(nil)
	_ TapToPayResolver   = devicepay.Resolver(nil)
)

type stubResolver struct{ keys, outcomes []string }

func (s *stubResolver) Resolve(k, outcome string) string {
	s.keys = append(s.keys, k)
	s.outcomes = append(s.outcomes, outcome)
	return `{"ok":true}`
}

type managerActor bool

func (m managerActor) IsManager() bool { return bool(m) }

// The Android shell registers the resolver with the bridge; a manager's
// resolve reaches it, a cashier's never does, and nil un-registers.
func TestSetTapToPayResolver_RegistersWithDevicepay(t *testing.T) {
	allowTestProvider(t)
	t.Cleanup(func() { SetTapToPayResolver(nil) })
	stub := &stubResolver{}
	SetTapToPayResolver(stub)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := devicepay.Resolve(ctx, managerActor(false), "stripe", "k1", devicepay.OutcomeNotCharged); got.OK || len(stub.keys) != 0 {
		t.Fatalf("cashier resolve = %+v, keys %v", got, stub.keys)
	}
	if got := devicepay.Resolve(ctx, managerActor(false), "stripe", "k1", devicepay.OutcomeCharged); got.OK || got.Reason != devicepay.ReasonForbidden || len(stub.keys) != 0 {
		t.Fatalf("cashier charged resolve = %+v, keys %v", got, stub.keys)
	}
	if got := devicepay.Resolve(ctx, managerActor(true), "stripe", "k1", "refund"); got.OK || len(stub.keys) != 0 {
		t.Fatalf("unknown outcome = %+v, keys %v", got, stub.keys)
	}
	if got := devicepay.Resolve(ctx, managerActor(true), "stripe", "k1", devicepay.OutcomeNotCharged); !got.OK || len(stub.keys) != 1 || stub.keys[0] != "k1" || stub.outcomes[0] != "not_charged" {
		t.Fatalf("manager resolve = %+v, keys %v outcomes %v", got, stub.keys, stub.outcomes)
	}
	if got := devicepay.Resolve(ctx, managerActor(true), "stripe", "k2", devicepay.OutcomeCharged); !got.OK || stub.outcomes[1] != "charged" {
		t.Fatalf("manager charged resolve = %+v, outcomes %v", got, stub.outcomes)
	}
	SetTapToPayResolver(nil)
	if got := devicepay.Resolve(ctx, managerActor(true), "stripe", "k1", devicepay.OutcomeNotCharged); got.Reason != devicepay.ReasonNotForeground {
		t.Fatalf("after SetTapToPayResolver(nil): %+v, want not_foreground", got)
	}
}

// UpdateBridge and apkprefetch.Prefetcher must stay method-for-method
// identical (ut-docs#6551): SetUpdateBridge relies on structural conversion.
var (
	_ apkprefetch.Prefetcher = UpdateBridge(nil)
	_ UpdateBridge           = apkprefetch.Prefetcher(nil)
)

type stubUpdateBridge struct{ calls int }

func (s *stubUpdateBridge) PrefetchUpdate() error           { s.calls++; return nil }
func (s *stubUpdateBridge) PrepareNightInstall(string) bool { return false }
func (s *stubUpdateBridge) CommitNightInstall() error       { return nil }

// ut-docs#6551: SelfUpdateActivity registers its prefetch bridge in onResume
// and clears it (null) in onPause.
func TestSetUpdateBridge_RegistersWithAndroidupdate(t *testing.T) {
	t.Cleanup(func() { SetUpdateBridge(nil) })
	stub := &stubUpdateBridge{}
	SetUpdateBridge(stub)
	got := apkprefetch.RegisteredPrefetcher()
	if got != apkprefetch.Prefetcher(stub) {
		t.Fatalf("RegisteredPrefetcher() = %#v, want the stub", got)
	}
	if err := got.PrefetchUpdate(); err != nil || stub.calls != 1 {
		t.Fatalf("PrefetchUpdate via the registered bridge: %v, calls=%d", err, stub.calls)
	}
	SetUpdateBridge(nil)
	if got := apkprefetch.RegisteredPrefetcher(); got != nil {
		t.Fatalf("after SetUpdateBridge(nil): %#v, want nil", got)
	}
}

// Resume is safe to call at any time, including before Start and after Stop
// (a shell fires it on every foreground): it never blocks and never panics.
func TestResume_SafeWhenNotRunning(t *testing.T) {
	done := make(chan struct{})
	go func() { Resume(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Resume blocked with no server running")
	}
}

// ADR-0222 / ut-docs#7097 T8: when the app comes back to the foreground the
// heal engine inside the running server asks the cloud about the credential
// at once, instead of waiting for a timer that did not run while the phone was
// suspended. The probe hook is replaced after Start to count the ask.
func TestResume_AsksTheHealEngineAboutTheCredential(t *testing.T) {
	dataDir := mobileTestEnv(t)
	if _, err := Start(dataDir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	probes := make(chan struct{}, 4)
	credheal.SetHooks(credheal.Hooks{Probe: func(context.Context) credheal.ProbeResult {
		probes <- struct{}{}
		return credheal.ProbeResult{OK: true}
	}})
	t.Cleanup(func() { credheal.SetHooks(credheal.Hooks{}) })

	Resume()
	select {
	case <-probes:
	case <-time.After(5 * time.Second):
		t.Fatal("Resume did not reach the heal engine: no credential probe within 5s")
	}
	if !IsRunning() {
		t.Fatal("Resume must never restart or stop a healthy server (a sale may be open)")
	}
}

// I3 (ut-docs#7327 review): the Android rules are Android-only. A gomobile
// build for iOS keeps exactly its previous behaviour: every interface, no
// connection gate, no marker, no LAN switch rules.
func TestStart_NotAndroidKeepsThePreviousBindAndNoGate(t *testing.T) {
	prev := androidRules
	androidRules = func() bool { return false }
	t.Cleanup(func() { androidRules = prev })
	dataDir := mobileTestEnv(t)
	t.Setenv("UT_LISTEN_ADDR", "")
	t.Setenv("UT_LAN_GATE", "")
	if err := lanandroid.SetMarker(dataDir, false); err != nil {
		t.Fatal(err)
	}
	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, port, _ := net.SplitHostPort(addr)
	if got := os.Getenv("UT_LISTEN_ADDR"); got != "0.0.0.0:"+port {
		t.Fatalf("UT_LISTEN_ADDR = %q, want 0.0.0.0:%s (iOS binds every interface, as before)", got, port)
	}
	if os.Getenv("UT_LAN_GATE") == "1" {
		t.Fatal("iOS never had the connection gate; it must not be installed")
	}
	if lanandroid.Enabled() {
		t.Fatal("the Android rules must not be enabled on a non-Android build")
	}
	if got := listenHost(dataDir); got != "0.0.0.0" {
		t.Fatalf("listenHost = %q, want 0.0.0.0 off Android even without a marker", got)
	}
	if lanandroid.EffectiveNow() || LanServerOn() {
		t.Fatal("the Android LAN answer must be OFF where the rules do not apply")
	}
}

// I2: a restart requested while Start is still booting is not dropped: the
// restarter's readiness reports false until a server instance exists.
func TestRestartReady_FalseUntilTheServerIsUp(t *testing.T) {
	mu.Lock()
	saved := inst
	inst = nil
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); inst = saved; mu.Unlock() })
	if restartReady() {
		t.Fatal("no instance yet (Start still booting): a restart cannot run")
	}
	mu.Lock()
	inst = &instance{done: make(chan struct{})}
	mu.Unlock()
	if !restartReady() {
		t.Fatal("a live instance: the restart can run")
	}
}

// ADR-0235: the reader channel binds loopback whatever the marker says, and
// removes a stale marker (a restored backup must not open the device).
func TestListenHost_ReaderChannelForcesLoopbackAndDropsMarker(t *testing.T) {
	dir := t.TempDir()
	if err := lanandroid.SetMarker(dir, true); err != nil {
		t.Fatal(err)
	}
	if got := listenHost(dir); got != "0.0.0.0" {
		t.Fatalf("precondition: non-reader with marker = %q", got)
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	if got := listenHost(dir); got != "127.0.0.1" {
		t.Fatalf("reader + marker: %q, want loopback", got)
	}
	if lanandroid.MarkerOn(dir) {
		t.Fatal("reader must remove the stale marker")
	}
	old := androidRules
	androidRules = func() bool { return false }
	defer func() { androidRules = old }()
	if got := listenHost(dir); got != "127.0.0.1" {
		t.Fatalf("reader on a non-android embedding: %q, want loopback", got)
	}
}

func TestShellCookie_OnlyOnTheReaderChannel(t *testing.T) {
	if got := ShellCookie(); got != "" {
		t.Fatalf("non-reader cookie = %q, want empty", got)
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	a := ShellCookie()
	if len(a) != 64 || a != ShellCookie() {
		t.Fatalf("reader cookie must be a stable 64-char value, got %q", a)
	}
	if ReportedInstallChannel() != "reader" {
		t.Fatalf("channel readback = %q", ReportedInstallChannel())
	}
}

// ut-docs#8000: Kotlin asks Go whether the self-order pin may be requested.
func TestKioskPinReady_ReadsProvider(t *testing.T) {
	t.Cleanup(func() { kiosk.PinReadyProvider.Store(nil) })
	kiosk.PinReadyProvider.Store(nil)
	if KioskPinReady() {
		t.Fatal("KioskPinReady() = true with no provider")
	}
	yes := func() bool { return true }
	kiosk.PinReadyProvider.Store(&yes)
	if !KioskPinReady() {
		t.Fatal("KioskPinReady() = false with a ready provider")
	}
	no := func() bool { return false }
	kiosk.PinReadyProvider.Store(&no)
	if KioskPinReady() {
		t.Fatal("KioskPinReady() = true with a not-ready provider")
	}
}

type stubPowerBridge struct{ calls int }

func (s *stubPowerBridge) CloseApp() error { s.calls++; return nil }

// MainActivity registers its PowerBridge in onResume and clears it in
// onPause; the registered object is what the Power panel's Close app calls.
func TestSetPowerBridge_RegistersWithPowerctl(t *testing.T) {
	t.Cleanup(func() { SetPowerBridge(nil) })
	stub := &stubPowerBridge{}
	SetPowerBridge(stub)
	if powerctl.Close() != powerctl.CloseNative {
		t.Fatalf("Close() = %q with a bridge registered, want native", powerctl.Close())
	}
	if err := powerctl.CloseApp(); err != nil || stub.calls != 1 {
		t.Fatalf("CloseApp via the registered bridge: %v, calls=%d", err, stub.calls)
	}
	SetPowerBridge(nil)
	if powerctl.Close() == powerctl.CloseNative {
		t.Fatal("after SetPowerBridge(nil) Close app is still offered natively")
	}
}
