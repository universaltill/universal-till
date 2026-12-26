package plugins

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// buildTCPGuest compiles the wasip1 TCP test guest once per test run.
func buildTCPGuest(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "tcp_guest.wasm")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/tcp_guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build wasip1 tcp guest: %v\n%s", err, raw)
	}
	return out
}

// startTCPFixture listens on a real loopback socket — NOT a mock — and runs
// handler on every accepted connection. Returns host, port, an accept
// counter, and a channel delivering the accepted conns to the test.
func startTCPFixture(t *testing.T, handler func(net.Conn)) (string, int, *atomic.Int32, <-chan net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	var accepts atomic.Int32
	conns := make(chan net.Conn, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			conns <- conn
			if handler != nil {
				go handler(conn)
			}
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, &accepts, conns
}

// runTCPGuest fires one event carrying the scenario payload through the real
// wasm module and returns the results the guest recorded in plugin storage.
func runTCPGuest(t *testing.T, w *WasmRuntime, d *sql.DB, pluginID string, payload map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(payload)
	ev := Event{ID: "ev1", Type: "test.tcp", Timestamp: time.Now(), Payload: raw}
	w.mu.Lock()
	w.db = d
	w.hasTCP[pluginID] = true // widen the deadline as Sync would for tcp: grants
	w.mu.Unlock()
	if _, err := w.HandleEvent(context.Background(), pluginID, ev); err != nil {
		t.Fatalf("HandleEvent: %v", err)
	}
	return readGuestResults(t, d, pluginID)
}

func readGuestResults(t *testing.T, d *sql.DB, pluginID string) map[string]any {
	t.Helper()
	raw, err := data.NewPluginRepo(d).StorageGet(context.Background(), pluginID, "results")
	if err != nil {
		t.Fatalf("read results: %v", err)
	}
	var results map[string]any
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatalf("parse results %s: %v", raw, err)
	}
	return results
}

// revokePerm flips an already-granted permission back to not-granted,
// without un-declaring it -- the shape of a live revoke from the plugins
// admin UI (ut-docs#606 item 1's regression test uses this to prove
// tcp_write/tcp_read stop authorizing an already-open handle immediately,
// rather than only on the next tcp_open).
func revokePerm(t *testing.T, d *sql.DB, pluginID, perm string) {
	t.Helper()
	if err := data.NewPluginRepo(d).SetPermission(context.Background(), pluginID, perm, false); err != nil {
		t.Fatalf("revoke %s: %v", perm, err)
	}
}

func newTCPTestRuntime(t *testing.T, guest, pluginID string) *WasmRuntime {
	t.Helper()
	w := NewWasmRuntime(t.TempDir())
	if err := w.load(context.Background(), pluginID, "1.0.0", guest); err != nil {
		t.Fatalf("load: %v", err)
	}
	// tcpConns is a package-level registry (it must outlive per-event module
	// instances), so a test's handles and handle-counter otherwise leak into
	// the NEXT run of the same test under -count=2/-shuffle (review finding
	// N5) since every test here reuses the same literal pluginID. Reset this
	// plugin's slice of the shared registry on both ends of the test.
	tcpConns.CloseAll(pluginID)
	t.Cleanup(func() { tcpConns.CloseAll(pluginID) })
	return w
}

// Without any tcp: grant, tcp_open must return -2 (denied) and the fixture
// server must never see a connection.
func TestHostTCPOpenDeniedWithoutPermission(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpdenied"
	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")       // results only; no tcp: grant
	grantPerm(t, d, pluginID, "net:127.0.0.1") // net: must NOT satisfy tcp:

	host, port, accepts, _ := startTCPFixture(t, nil)
	w := newTCPTestRuntime(t, guest, pluginID)

	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "roundtrip", "host": host, "port": port,
		"connect_timeout_ms": 1000, "read_timeout_ms": 1000, "send": "x",
	})
	if res["open_code"] != float64(hostErrDenied) {
		t.Fatalf("open_code = %v, want %d (denied)", res["open_code"], hostErrDenied)
	}
	if n := accepts.Load(); n != 0 {
		t.Fatalf("device saw %d connection(s) without a tcp: grant", n)
	}
}

// TestHostTCPWriteReadDeniedAfterLiveRevocation proves ut-docs#606 item 1:
// tcp_write/tcp_read re-check the plugin's tcp: grant on every call, not
// only once at tcp_open, so revoking a plugin's tcp:<host>:<port>
// permission mid-flight denies its very next write/read on an
// already-open socket -- matching wasm_hostfns.go's documented invariant
// that every capability is permission-gated PER CALL and revocable live.
// Before the fix, tcp_write/tcp_read authorized purely via the open
// handle and this revoke had no effect until the plugin was next disabled.
func TestHostTCPWriteReadDeniedAfterLiveRevocation(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcprevoke"

	host, port, _, conns := startTCPFixture(t, nil)
	perm := fmt.Sprintf("tcp:%s:%d", host, port)

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, perm)

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "openonly", "host": host, "port": port,
		"connect_timeout_ms": 2000,
	})
	if res["open_code"] != float64(0) {
		t.Fatalf("open_code = %v, want 0", res["open_code"])
	}

	var deviceConn net.Conn
	select {
	case deviceConn = <-conns:
	case <-time.After(2 * time.Second):
		t.Fatal("fixture never received the connection")
	}
	defer deviceConn.Close()

	revokePerm(t, d, pluginID, perm)

	// Direct host-function calls, bypassing the guest: both fail the
	// permission re-check before ever touching the module, so a nil
	// api.Module is safe here (readGuest/m.Memory() are never reached).
	bgCtx := withHostState(context.Background(), &hostState{pluginID: pluginID, db: d})
	if got := hostTCPWrite(bgCtx, nil, 0, 0, 0); got != hostErrDenied {
		t.Errorf("tcp_write after live revoke = %d, want %d (denied)", got, hostErrDenied)
	}
	if got := hostTCPRead(bgCtx, nil, 0, 0, 1, 100); got != hostErrDenied {
		t.Errorf("tcp_read after live revoke = %d, want %d (denied)", got, hostErrDenied)
	}
}

// TestHostTCPExactPermissionBoundary proves the exact-match half of the
// tcp: grant model at the host-function layer (ut-docs#606 item 4) -- a
// plugin granted only tcp:<host>:<portA> is denied dialing <portB> on the
// SAME host. Previously the exact-match behavior was only proven at the
// "some grant vs none" level (TestHostTCPOpenDeniedWithoutPermission).
func TestHostTCPExactPermissionBoundary(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpboundary"

	hostA, portA, acceptsA, _ := startTCPFixture(t, nil)
	_, portB, acceptsB, _ := startTCPFixture(t, nil) // different port, same host

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", hostA, portA)) // grant covers portA only

	w := newTCPTestRuntime(t, guest, pluginID)

	// Same host, a DIFFERENT port the grant does not cover -- must be denied.
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "openonly", "host": hostA, "port": portB,
		"connect_timeout_ms": 1000,
	})
	if res["open_code"] != float64(hostErrDenied) {
		t.Fatalf("open_code (ungranted port) = %v, want %d (denied)", res["open_code"], hostErrDenied)
	}
	if n := acceptsB.Load(); n != 0 {
		t.Fatalf("device on the ungranted port saw %d connection(s)", n)
	}

	// The actually-granted host:port still works -- proves the denial above
	// is the exact-match boundary, not a broken grant lookup altogether.
	res = runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "openonly", "host": hostA, "port": portA,
		"connect_timeout_ms": 1000,
	})
	if res["open_code"] != float64(0) {
		t.Fatalf("open_code (granted port) = %v, want 0", res["open_code"])
	}
	if n := acceptsA.Load(); n != 1 {
		t.Fatalf("device on the granted port saw %d connection(s), want 1", n)
	}
}

// TestHostTCPCrossPluginHandleRejected proves rejection at the HOST-FUNCTION
// layer (ut-docs#606 item 4), not just the bare registry
// (TestTCPConnRegistry's "plugin.b sees plugin.a's handle" case already
// covers that level). hostTCPWrite/hostTCPRead/hostTCPClose all resolve the
// caller's registry slot from stateFrom(ctx)'s hostState.pluginID -- never
// from anything a guest itself claims -- so plugin B, even holding its OWN
// valid grant for the same address, cannot touch handle 0 opened by plugin
// A: B's slice of the shared registry simply has no such entry.
func TestHostTCPCrossPluginHandleRejected(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginA = "com.test.tcpcrossA"
	const pluginB = "com.test.tcpcrossB"

	host, port, _, _ := startTCPFixture(t, nil)
	perm := fmt.Sprintf("tcp:%s:%d", host, port)

	seedPlugin(t, d, pluginA)
	grantPerm(t, d, pluginA, "storage")
	grantPerm(t, d, pluginA, perm)
	seedPlugin(t, d, pluginB)
	grantPerm(t, d, pluginB, "storage")
	grantPerm(t, d, pluginB, perm) // B's own valid grant for the SAME address

	w := newTCPTestRuntime(t, guest, pluginA)
	tcpConns.CloseAll(pluginB)
	t.Cleanup(func() { tcpConns.CloseAll(pluginB) })

	res := runTCPGuest(t, w, d, pluginA, map[string]any{
		"mode": "openonly", "host": host, "port": port,
		"connect_timeout_ms": 2000,
	})
	if res["open_code"] != float64(0) {
		t.Fatalf("plugin A open_code = %v, want 0", res["open_code"])
	}

	// Plugin B addressing handle 0: for B's own registry slot that handle
	// doesn't exist (it's A's) -- Get fails before m/dstCap are ever
	// touched, so nil/zero arguments here are safe.
	bCtx := withHostState(context.Background(), &hostState{pluginID: pluginB, db: d})
	if got := hostTCPWrite(bCtx, nil, 0, 0, 0); got != hostErrNotFound {
		t.Errorf("hostTCPWrite cross-plugin handle 0 = %d, want %d (not found)", got, hostErrNotFound)
	}
	if got := hostTCPRead(bCtx, nil, 0, 0, 0, 0); got != hostErrNotFound {
		t.Errorf("hostTCPRead cross-plugin handle 0 = %d, want %d (not found)", got, hostErrNotFound)
	}
	if got := hostTCPClose(bCtx, 0); got != 0 {
		t.Errorf("hostTCPClose cross-plugin handle 0 = %d, want 0 (idempotent no-op)", got)
	}

	// Plugin A's own handle must be untouched by B's no-op close attempt.
	if _, _, ok := tcpConns.GetWithAddr(pluginA, 0); !ok {
		t.Error("plugin A's handle was affected by plugin B's cross-plugin close attempt")
	}
}

// Exact tcp:<host>:<port> grant: full open/write/read/close round trip with
// real bytes over a real socket, close idempotent.
func TestHostTCPExactGrantRoundTrip(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpexact"

	host, port, _, _ := startTCPFixture(t, func(conn net.Conn) {
		defer conn.Close()
		buf := make([]byte, 1024)
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		_, _ = conn.Write(append([]byte("ack:"), buf[:n]...))
	})

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "roundtrip", "host": host, "port": port,
		"connect_timeout_ms": 2000, "read_timeout_ms": 2000, "send": "hello-zvt",
	})

	if res["open_code"] != float64(0) {
		t.Fatalf("open_code = %v, want 0 (first handle)", res["open_code"])
	}
	if res["write_code"] != float64(len("hello-zvt")) {
		t.Errorf("write_code = %v, want %d", res["write_code"], len("hello-zvt"))
	}
	if res["read_data"] != "ack:hello-zvt" {
		t.Errorf("read_data = %q, want %q (read_code=%v)", res["read_data"], "ack:hello-zvt", res["read_code"])
	}
	if res["close_code"] != float64(0) || res["close_again_code"] != float64(0) {
		t.Errorf("close not idempotent: close=%v again=%v", res["close_code"], res["close_again_code"])
	}
}

// The tcp:* wildcard (review-gated, same convention as net:*) passes the
// NAME check for any host:port, but since ut-docs#2891 (review M1) it reaches
// public addresses only: a loopback device like this fixture needs the exact
// tcp:<host>:<port> grant. The public-address and LAN cases are in
// wasm_tcp_egress_test.go (TestHostTCPEgressPolicy).
func TestHostTCPWildcardGrant(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpwild"

	host, port, accepts, _ := startTCPFixture(t, func(conn net.Conn) {
		defer conn.Close()
		buf := make([]byte, 64)
		if n, err := conn.Read(buf); err == nil {
			_, _ = conn.Write(buf[:n])
		}
	})

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, "tcp:*") // wildcard, NOT the exact host:port

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "roundtrip", "host": host, "port": port,
		"connect_timeout_ms": 2000, "read_timeout_ms": 2000, "send": "ping",
	})
	if res["open_code"] != float64(hostErrDenied) {
		t.Fatalf("tcp:* reached a loopback device; open_code = %v, want %d (denied)", res["open_code"], hostErrDenied)
	}
	if n := accepts.Load(); n != 0 {
		t.Fatalf("loopback device saw %d connection(s) under tcp:* alone", n)
	}
}

// Dialing a refused port (127.0.0.1:1, nothing listens) fails fast with -3 —
// a broken terminal must never hang the till.
func TestHostTCPConnectFailure(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpdead"

	// Port 1 on loopback is refused at once; a closed ephemeral port can be
	// reused by a later listener in the same binary (ut-docs#5080).
	const port = 1

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:127.0.0.1:%d", port))

	w := newTCPTestRuntime(t, guest, pluginID)
	start := time.Now()
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "roundtrip", "host": "127.0.0.1", "port": port,
		"connect_timeout_ms": 500, "read_timeout_ms": 500, "send": "x",
	})
	if res["open_code"] != float64(hostErrInternal) {
		t.Fatalf("open_code = %v, want %d (internal)", res["open_code"], hostErrInternal)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("connect failure took %v — the timeout is not bounding the dial", elapsed)
	}
}

// A device that accepts but never answers: the read comes back -3 after the
// guest's own read deadline instead of hanging until the event deadline.
func TestHostTCPReadTimeout(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpsilent"

	host, port, _, _ := startTCPFixture(t, nil) // accepts, never writes

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	start := time.Now()
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "readtimeout", "host": host, "port": port,
		"connect_timeout_ms": 2000, "read_timeout_ms": 200,
	})
	if res["read_code"] != float64(hostErrInternal) {
		t.Fatalf("read_code = %v, want %d (timeout → internal)", res["read_code"], hostErrInternal)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("silent read took %v — the read deadline is not applied", elapsed)
	}
}

// TestHostTCPInvalidPtrDoesNotConsumeSocketBytes proves the ut-docs#614 fix:
// hostTCPRead ('internal/plugins/wasm_tcp.go') validates the guest-supplied
// destination region is addressable BEFORE reading off the socket, so a
// guest-supplied out-of-bounds dstPtr returns hostErrInvalid without
// silently consuming (and losing) bytes already sitting in the connection's
// receive buffer. The fixture pushes a known payload immediately on accept
// (no request needed); the guest's "invalidptrread" mode issues one
// deliberately-bad-pointer read, then one normal read — which must still
// return the SAME pushed payload. Before the fix, the bad-pointer call
// would already have pulled the payload off the socket via conn.Read
// before discovering the write would fail, permanently losing it — the
// second, valid read would then time out or see nothing.
func TestHostTCPInvalidPtrDoesNotConsumeSocketBytes(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpinvalidptr"
	const pushed = "pushed-before-any-request"

	host, port, _, _ := startTCPFixture(t, func(conn net.Conn) {
		defer conn.Close()
		_, _ = conn.Write([]byte(pushed))
		// Keep the connection open briefly so the guest's second read has
		// time to land — the test's own read deadline bounds the wait.
		time.Sleep(500 * time.Millisecond)
	})

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "invalidptrread", "host": host, "port": port,
		"connect_timeout_ms": 2000, "read_timeout_ms": 2000,
	})
	if res["invalid_code"] != float64(hostErrInvalid) {
		t.Fatalf("invalid_code = %v, want %d (hostErrInvalid) for an out-of-bounds dstPtr", res["invalid_code"], hostErrInvalid)
	}
	if res["read_data"] != pushed {
		t.Fatalf("read_data = %q, want %q — the invalid-pointer read consumed/lost the pushed bytes (read_code=%v)", res["read_data"], pushed, res["read_code"])
	}
}

// A plugin holds at most 4 concurrent handles: the fifth open returns -4.
// Handles are sequential per plugin starting at 0.
func TestHostTCPMaxHandles(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpmax"

	host, port, _, _ := startTCPFixture(t, nil)

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "maxhandles", "host": host, "port": port,
		"connect_timeout_ms": 2000,
	})
	rawCodes, ok := res["open_codes"].([]any)
	if !ok || len(rawCodes) != 5 {
		t.Fatalf("open_codes = %v, want 5 entries", res["open_codes"])
	}
	for i := 0; i < 4; i++ {
		if rawCodes[i] != float64(i) {
			t.Errorf("open #%d = %v, want sequential handle %d", i+1, rawCodes[i], i)
		}
	}
	if rawCodes[4] != float64(hostErrInvalid) {
		t.Errorf("fifth open = %v, want %d (max handles exceeded)", rawCodes[4], hostErrInvalid)
	}
}

// A disabled/removed plugin never leaks an open socket: Sync dropping the
// module must force-close every registry handle. Asserted on the REAL device
// side — the fixture's accepted net.Conn reads EOF after the Sync.
func TestHostTCPCloseAllOnPluginUnload(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpunload"

	host, port, _, conns := startTCPFixture(t, nil)

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "openonly", "host": host, "port": port,
		"connect_timeout_ms": 2000,
	})
	if res["open_code"] != float64(0) {
		t.Fatalf("open_code = %v, want 0", res["open_code"])
	}

	var deviceConn net.Conn
	select {
	case deviceConn = <-conns:
	case <-time.After(2 * time.Second):
		t.Fatal("fixture never received the connection")
	}
	defer deviceConn.Close()

	// The handle survives the event (the registry outlives the instance).
	if _, _, ok := tcpConns.GetWithAddr(pluginID, 0); !ok {
		t.Fatal("open handle not in the registry after the event")
	}

	// Deactivate the plugin and Sync: the module is dropped and CloseAll
	// must fire at the same point hasNet/hasTCP bookkeeping is cleared.
	if _, err := d.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, pluginID); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	w.Sync(context.Background(), d)
	defer SharedBus(d).ResetSubscribers()

	if _, _, ok := tcpConns.GetWithAddr(pluginID, 0); ok {
		t.Error("registry still holds the handle after unload")
	}
	_ = deviceConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	if _, err := deviceConn.Read(buf); err == nil {
		t.Error("device-side read succeeded — the socket was not closed on unload")
	}
}

// TestHostTCPCloseAllOnPluginVersionUpdate proves ut-docs#606 item 2: a
// plugin updated to a new version -- not just disabled/removed -- must also
// have its OLD module's open TCP handles force-closed. Before the fix,
// Sync's module-drop loop only covered `!active[id]`; an updated plugin
// stays active, so w.load's recompile branch swapped in a new compiled
// module while the old module's sockets (now unreachable -- nothing
// references the old module anymore) sat open until the plugin was next
// disabled or the process exited. Asserted on the REAL device side, same
// as TestHostTCPCloseAllOnPluginUnload.
func TestHostTCPCloseAllOnPluginVersionUpdate(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpversionbump"

	host, port, _, conns := startTCPFixture(t, nil)

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	res := runTCPGuest(t, w, d, pluginID, map[string]any{
		"mode": "openonly", "host": host, "port": port,
		"connect_timeout_ms": 2000,
	})
	if res["open_code"] != float64(0) {
		t.Fatalf("open_code = %v, want 0", res["open_code"])
	}

	var deviceConn net.Conn
	select {
	case deviceConn = <-conns:
	case <-time.After(2 * time.Second):
		t.Fatal("fixture never received the connection")
	}
	defer deviceConn.Close()

	if _, _, ok := tcpConns.GetWithAddr(pluginID, 0); !ok {
		t.Fatal("open handle not in the registry after the event")
	}

	// Sync loads by convention (baseDir/pluginID/version/entrypoint), unlike
	// newTCPTestRuntime's direct w.load(context.Background(), guest) above -- so the "new version"
	// needs a real module on disk at that path, or Sync's own load would
	// fail and never reach the recompile branch this test exercises. Same
	// guest bytes are fine: the point is the version STRING changed, which
	// is what w.load's recompile check keys on.
	newVersionDir := filepath.Join(w.baseDir, pluginID, "2.0.0")
	if err := os.MkdirAll(newVersionDir, 0o755); err != nil {
		t.Fatalf("mkdir new version dir: %v", err)
	}
	guestBytes, err := os.ReadFile(guest)
	if err != nil {
		t.Fatalf("read guest bytes: %v", err)
	}
	if err := os.WriteFile(filepath.Join(newVersionDir, "plugin.wasm"), guestBytes, 0o644); err != nil {
		t.Fatalf("write new version module: %v", err)
	}

	// Bump the plugin's version and Sync: the plugin stays active
	// throughout, so this exercises w.load's recompile branch, not Sync's
	// own !active[id] drop branch. plugin_catalog is keyed (id, version) —
	// a version bump is a new catalog row, like a real publish, not an
	// UPDATE of the 1.0.0 row (which plugins.version still needs to FK to
	// were we to touch it, since this fixture doesn't remove 1.0.0).
	if _, err := d.Exec(`INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		VALUES (?, '2.0.0', 'test', 'wasm', './plugin.wasm', 'file://x', 'x', '0.0.1', '1.0', datetime('now'))`, pluginID); err != nil {
		t.Fatalf("seed new catalog version: %v", err)
	}
	if _, err := d.Exec(`UPDATE plugins SET version = '2.0.0' WHERE id = ?`, pluginID); err != nil {
		t.Fatalf("bump installed version: %v", err)
	}
	w.Sync(context.Background(), d)
	defer SharedBus(d).ResetSubscribers()

	if _, _, ok := tcpConns.GetWithAddr(pluginID, 0); ok {
		t.Error("registry still holds the old version's handle after a version update")
	}
	_ = deviceConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	if _, err := deviceConn.Read(buf); err == nil {
		t.Error("device-side read succeeded — the old module's socket was not closed on version update")
	}
}

// Sync populates hasTCP from granted tcp: permissions the same way it does
// hasNet from net:, and callDeadline widens the deadline for either.
func TestWasmRuntimeTCPTimeoutWidening(t *testing.T) {
	w := NewWasmRuntime(t.TempDir())
	const pluginID = "com.test.tcptimeout"

	if got := deadlineOf(w, pluginID, "payment.zvt.authorize"); got != 2*time.Second {
		t.Fatalf("default timeout = %v, want 2s", got)
	}
	w.mu.Lock()
	w.hasTCP[pluginID] = true
	w.mu.Unlock()
	// ut-docs#1762: an authorize/refund event for a net/TCP-permitted
	// plugin gets the paymentGateTimeout floor (30s), not the generic 10s
	// netTimeout — a real chip-and-PIN authorization routinely takes
	// longer than 10s on its own.
	if got := deadlineOf(w, pluginID, "payment.zvt.authorize"); got != 30*time.Second {
		t.Fatalf("tcp-permitted authorize timeout = %v, want paymentGateTimeout 30s", got)
	}
	// A non-authorize/refund event for the same plugin still gets the
	// plain netTimeout — the widening is scoped to the payment-gate class.
	if got := deadlineOf(w, pluginID, "some.other.event"); got != 10*time.Second {
		t.Fatalf("tcp-permitted non-gate timeout = %v, want netTimeout 10s", got)
	}
}

func TestPluginHasTCPPermission(t *testing.T) {
	d := hostfnTestDB(t)
	ctx := context.Background()

	const withTCP = "com.test.hastcp"
	seedPlugin(t, d, withTCP)
	grantPerm(t, d, withTCP, "tcp:192.168.1.50:20007")
	if !permitted(pluginHasTCPPermission(ctx, d, withTCP)) {
		t.Error("granted tcp:<host>:<port> not detected")
	}

	const netOnly = "com.test.netonly"
	seedPlugin(t, d, netOnly)
	grantPerm(t, d, netOnly, "net:api.example.com")
	if permitted(pluginHasTCPPermission(ctx, d, netOnly)) {
		t.Error("net: grant must not count as tcp:")
	}
}

// Registry unit semantics: per-plugin sequential handles, isolation between
// plugins, idempotent Close, CloseAll clears everything for one plugin only.
func TestTCPConnRegistry(t *testing.T) {
	r := newTCPConnRegistry()
	fixtureConn := func() net.Conn {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { c1.Close(); c2.Close() })
		return c1
	}

	hA0, ok := r.Open("plugin.a", fixtureConn(), "1.2.3.4:1")
	if !ok || hA0 != 0 {
		t.Fatalf("first handle for plugin.a = %d,%v, want 0,true", hA0, ok)
	}
	hA1, _ := r.Open("plugin.a", fixtureConn(), "1.2.3.4:2")
	if hA1 != 1 {
		t.Fatalf("second handle = %d, want sequential 1", hA1)
	}
	hB0, _ := r.Open("plugin.b", fixtureConn(), "1.2.3.4:1")
	if hB0 != 0 {
		t.Fatalf("plugin.b first handle = %d, want its own sequence starting 0", hB0)
	}

	if _, _, ok := r.GetWithAddr("plugin.a", hA0); !ok {
		t.Error("GetWithAddr lost an open handle")
	}
	if _, _, ok := r.GetWithAddr("plugin.a", 99); ok {
		t.Error("GetWithAddr returned an unknown handle")
	}
	if _, _, ok := r.GetWithAddr("plugin.b", hA1); ok {
		t.Error("plugin.b sees plugin.a's handle")
	}

	r.Close("plugin.a", hA0)
	if _, _, ok := r.GetWithAddr("plugin.a", hA0); ok {
		t.Error("handle still present after Close")
	}
	r.Close("plugin.a", hA0) // idempotent: closing again must not panic

	// Handles are never reused within a plugin's lifetime.
	hA2, _ := r.Open("plugin.a", fixtureConn(), "1.2.3.4:3")
	if hA2 != 2 {
		t.Errorf("handle after close = %d, want 2 (no reuse)", hA2)
	}

	r.CloseAll("plugin.a")
	if _, _, ok := r.GetWithAddr("plugin.a", hA1); ok {
		t.Error("CloseAll left plugin.a handles behind")
	}
	if _, _, ok := r.GetWithAddr("plugin.b", hB0); !ok {
		t.Error("CloseAll(plugin.a) closed plugin.b's handle")
	}
	r.CloseAll("plugin.b")
}

// TestTCPConnRegistryHandleNumberingAfterCloseAll documents ut-docs#606
// item 3's accepted (not fixed) behavior: CloseAll deletes the plugin's
// handle counter along with its handles, so numbering restarts at 0 on the
// NEXT registration lifetime for that plugin (a disable→re-enable cycle, or
// a version reload). This is deliberately not "never reused" in the
// stronger, whole-registry sense -- see tcpConnRegistry's and CloseAll's
// doc comments for why the gap is accepted: a plugin can only ever alias
// its own past connections this way.
func TestTCPConnRegistryHandleNumberingAfterCloseAll(t *testing.T) {
	r := newTCPConnRegistry()
	fixtureConn := func() net.Conn {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { c1.Close(); c2.Close() })
		return c1
	}

	h0, _ := r.Open("plugin.reload", fixtureConn(), "1.2.3.4:1")
	h1, _ := r.Open("plugin.reload", fixtureConn(), "1.2.3.4:2")
	if h0 != 0 || h1 != 1 {
		t.Fatalf("handles before CloseAll = %d,%d, want 0,1", h0, h1)
	}

	r.CloseAll("plugin.reload")

	h2, ok := r.Open("plugin.reload", fixtureConn(), "1.2.3.4:1")
	if !ok || h2 != 0 {
		t.Fatalf("first handle after CloseAll = %d,%v, want 0,true (numbering resets)", h2, ok)
	}
	r.CloseAll("plugin.reload")
}

// Max concurrent handles per plugin is 4 at the registry level too.
func TestTCPConnRegistryMaxHandles(t *testing.T) {
	r := newTCPConnRegistry()
	for i := 0; i < maxTCPHandlesPerPlugin; i++ {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { c1.Close(); c2.Close() })
		if _, ok := r.Open("plugin.max", c1, fmt.Sprintf("1.2.3.4:%d", i)); !ok {
			t.Fatalf("open #%d refused below the cap", i+1)
		}
	}
	c1, c2 := net.Pipe()
	t.Cleanup(func() { c1.Close(); c2.Close() })
	if _, ok := r.Open("plugin.max", c1, "1.2.3.4:99"); ok {
		t.Fatal("open beyond the per-plugin cap succeeded")
	}
	r.CloseAll("plugin.max")
}

// Review finding N1 (ut-docs#542): a plain fmt.Sprintf("%s:%d", host, port)
// breaks on any host containing a colon -- every IPv6 literal. tcpAddr must
// bracket correctly (net.JoinHostPort's job), and must leave IPv4/hostnames
// unchanged since existing permission grants and docs use the bare form.
func TestTCPAddr(t *testing.T) {
	cases := []struct {
		host string
		port uint32
		want string
	}{
		{"127.0.0.1", 20007, "127.0.0.1:20007"},
		{"terminal.local", 8080, "terminal.local:8080"},
		{"::1", 20007, "[::1]:20007"},
		{"fe80::1", 20007, "[fe80::1]:20007"},
		{"2001:db8::5", 443, "[2001:db8::5]:443"},
	}
	for _, c := range cases {
		if got := tcpAddr(c.host, c.port); got != c.want {
			t.Errorf("tcpAddr(%q, %d) = %q, want %q", c.host, c.port, got, c.want)
		}
	}
}

// tcp timeouts are clamped to sane bounds so a plugin can neither pass 0
// (block forever semantics) nor an hour.
func TestClampTCPTimeout(t *testing.T) {
	if got := clampTCPTimeoutMs(0, maxTCPDialTimeoutMs); got != 1*time.Millisecond {
		t.Errorf("clamp(0) = %v, want 1ms floor", got)
	}
	if got := clampTCPTimeoutMs(500, maxTCPDialTimeoutMs); got != 500*time.Millisecond {
		t.Errorf("clamp(500) = %v, want 500ms", got)
	}
	if got := clampTCPTimeoutMs(999999, maxTCPDialTimeoutMs); got != 15*time.Second {
		t.Errorf("dial clamp(999999) = %v, want 15s cap", got)
	}
	if got := clampTCPTimeoutMs(999999, maxTCPReadTimeoutMs); got != 30*time.Second {
		t.Errorf("read clamp(999999) = %v, want 30s cap", got)
	}
}

// Review finding B1 (ut-docs#542): a guest-requested read timeout LONGER
// than the plugin's own EVENT deadline must not let the host call outlive
// the event. HandleEvent's Blocking events are dispatched synchronously
// from the cashier's tender request (a payment.*.authorize call reaches
// here) — a device that never answers must freeze checkout for at most
// the event's own deadline, never for whatever the guest happened to ask
// tcp_read for. Silent fixture (accepts, never writes) + a read timeout
// (25s) deliberately longer than the tcp:-widened event deadline (10s)
// reproduces exactly what the independent review measured pre-fix:
// HandleEvent took ~25.03s. With effectiveDeadline in place it must
// return bounded by the event deadline instead (module killed at ctx
// expiry is an expected, not a failing, outcome here).
func TestHostTCPReadDoesNotOutliveEventDeadline(t *testing.T) {
	guest := buildTCPGuest(t)
	d := hostfnTestDB(t)
	const pluginID = "com.test.tcpdeadline"

	host, port, _, _ := startTCPFixture(t, nil) // accepts, never writes

	seedPlugin(t, d, pluginID)
	grantPerm(t, d, pluginID, "storage")
	grantPerm(t, d, pluginID, fmt.Sprintf("tcp:%s:%d", host, port))

	w := newTCPTestRuntime(t, guest, pluginID)
	w.mu.Lock()
	w.db = d
	w.hasTCP[pluginID] = true // event deadline widens to w.netTimeout
	eventDeadline := w.netTimeout
	w.mu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"mode": "readtimeout", "host": host, "port": port,
		"connect_timeout_ms": 2000,
		"read_timeout_ms":    25000, // longer than eventDeadline on purpose
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	ev := Event{ID: "ev1", Type: "test.tcp", Timestamp: time.Now(), Payload: payload}

	start := time.Now()
	// Any error here (e.g. the module being killed at the event deadline)
	// is an expected outcome of the fix, not a test failure -- the only
	// thing this test asserts is elapsed wall-clock time.
	_, _ = w.HandleEvent(context.Background(), pluginID, ev)
	elapsed := time.Since(start)

	slack := 3 * time.Second // process/CI overhead only, nowhere near 25s
	if elapsed > eventDeadline+slack {
		t.Fatalf("HandleEvent took %v for a guest read_timeout_ms of 25000, want bounded by the %v event deadline (+%v slack) -- B1 regression", elapsed, eventDeadline, slack)
	}
}
