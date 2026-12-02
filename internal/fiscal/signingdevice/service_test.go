//go:build tsecryptovision && tsesim

package signingdevice_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
)

func req(op string, kv ...string) []byte {
	m := map[string]string{"op": op}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	b, _ := json.Marshal(m)
	return b
}

func call(t *testing.T, s *signingdevice.Service, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(s.Call(bg, "com.test.p", b), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestService_ReadyAfterStart(t *testing.T) {
	r := newRig(t, true)
	r.start()
	st := r.svc.Status()
	if st.State != signingdevice.StateReady {
		t.Fatalf("state = %s kind=%s", st.State, st.Kind)
	}
	if st.Serial == "" || st.ClientID != testClient {
		t.Fatalf("status facts missing: %+v", st)
	}
	if sets, clears := r.counts(); sets != 0 || clears != 0 {
		t.Fatalf("a healthy card must not touch failing_since: %d/%d", sets, clears)
	}
}

// Test 3: the service opens once at start and never inside a sale op.
func TestService_NeverOpensInsideCall(t *testing.T) {
	r := newRig(t, true)
	r.start()
	r.clk.Advance(0)
	for i := 0; i < 3; i++ {
		a := call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("x")))
		if a["class"] != "ok" {
			t.Fatalf("start: %v", a)
		}
	}
	if g := r.card.GapViolations(); g != 0 {
		t.Fatalf("close-to-open gap violated %d times: the service re-opened the card during a call", g)
	}
	// The card goes away: calls answer without trying to open it again.
	r.card.RemoveCard()
	a := call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("x")))
	if a["class"] == "ok" {
		t.Fatalf("removed card signed: %v", a)
	}
	a = call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("x")))
	if a["class"] != "not_ready" {
		t.Fatalf("second call on a dropped card = %v, want not_ready without I/O", a)
	}
}

// Test 3b: a call under a 3000 ms deadline does not wait for maintenance.
func TestService_MaintenanceAnswersBusyAtOnce(t *testing.T) {
	r := newRig(t, true)
	r.start()
	hold, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = r.svc.Maintenance(bg, "export", func(context.Context, tse.Device) error {
			close(hold)
			<-release
			return nil
		})
	}()
	<-hold
	if r.svc.Blocker() == "" {
		t.Fatal("Blocker empty during maintenance")
	}
	ctx, cancel := context.WithTimeout(bg, 3*time.Second)
	defer cancel()
	t0 := time.Now()
	var m map[string]any
	_ = json.Unmarshal(r.svc.Call(ctx, "p", req("start", "process_type", "x", "process_data", b64("x"))), &m)
	if time.Since(t0) > 500*time.Millisecond {
		t.Fatalf("call waited %v for maintenance", time.Since(t0))
	}
	if m["class"] != "not_ready" || m["kind"] != "busy" {
		t.Fatalf("answer = %v", m)
	}
	if r.svc.Status().State != signingdevice.StateExportRunning {
		t.Fatal("status must show export_running")
	}
	close(release)
	time.Sleep(20 * time.Millisecond)
	if r.svc.Blocker() != "" {
		t.Fatal("Blocker must clear when maintenance ends")
	}
}

// Test 4: each failing row of design 2.6, SetFailing once per transition.
func TestService_StateMachine(t *testing.T) {
	cases := []struct {
		name string
		do   func(r *rig)
		want signingdevice.State
	}{
		{"storage full", func(r *rig) { r.card.FillStorage() }, signingdevice.StateFull},
		{"certificate expired", func(r *rig) {
			r.card.ExpireCertificate()
			call(r.t, r.svc, req("start", "process_type", "x", "process_data", b64("x")))
		}, signingdevice.StateCertExpired},
		{"certificate end passed by date", func(r *rig) { r.dev.set(r.clk.Now().Add(-time.Hour)) }, signingdevice.StateCertExpired},
		{"card removed", func(r *rig) { r.card.RemoveCard() }, signingdevice.StateNoCard},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, true)
			r.start()
			tc.do(r)
			r.refresh()
			if got := r.svc.Status().State; got != tc.want && !(tc.want == signingdevice.StateNoCard && got == signingdevice.StateCardRemoved) {
				t.Fatalf("state = %s, want %s (kind %s)", got, tc.want, r.svc.Status().Kind)
			}
			r.refresh()
			r.refresh()
			if sets, _ := r.counts(); sets != 1 {
				t.Fatalf("SetFailing called %d times over three polls, want exactly 1", sets)
			}
		})
	}
}

func TestService_WarningsDoNotFail(t *testing.T) {
	r := newRig(t, true)
	r.start()
	r.dev.set(r.clk.Now().Add(30 * 24 * time.Hour))
	r.refresh()
	st := r.svc.Status()
	if st.State != signingdevice.StateReady {
		t.Fatalf("state = %s", st.State)
	}
	has := func(w signingdevice.Warning) bool {
		for _, x := range st.Warnings {
			if x == w {
				return true
			}
		}
		return false
	}
	if !has(signingdevice.WarnCertExpiring) || !has(signingdevice.WarnOfflineUnconfirmed) {
		t.Fatalf("warnings = %v", st.Warnings)
	}
	if sets, _ := r.counts(); sets != 0 {
		t.Fatal("warnings must not set failing_since")
	}
}

// Test 5: card removed mid-finish, re-insert, time re-synced before signing.
func TestService_RemovedMidFinishThenReinsert(t *testing.T) {
	r := newRig(t, true)
	r.start()
	a := call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("a")))
	tx := a["tx"].(string)
	r.card.RemoveCard()
	a = call(t, r.svc, req("finish", "tx", tx, "process_type", "Kassenbeleg-V1", "process_data", b64("b")))
	if a["class"] != "outage" && a["class"] != "not_ready" {
		t.Fatalf("finish on a removed card = %v", a)
	}
	if a["class"] == "refused" {
		t.Fatal("a pulled card must never read as refused")
	}
	if s := r.svc.Status().State; !s.Failing() {
		t.Fatalf("state after pull = %s, want a failing state", s)
	}
	if sets, _ := r.counts(); sets != 1 {
		t.Fatalf("sets = %d", sets)
	}
	r.card.InsertCard()
	r.card.PowerCycle() // a re-plugged card has lost its clock
	r.refresh()
	if s := r.svc.Status(); s.State != signingdevice.StateReady {
		t.Fatalf("after re-insert state = %s kind=%s", s.State, s.Kind)
	}
	if _, clears := r.counts(); clears != 1 {
		t.Fatalf("clears = %d, want 1", clears)
	}
	a = call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("c")))
	if a["class"] != "ok" {
		t.Fatalf("sign after re-insert = %v (time not re-synced?)", a)
	}
}

// Test 6: power cycle then an open tx is reported and not started twice.
func TestService_PowerCycleAndOpenTransactions(t *testing.T) {
	r := newRig(t, true)
	r.start()
	a := call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("a")))
	tx := a["tx"].(string)
	r.card.PowerCycle()
	r.refresh()
	if s := r.svc.Status().State; s != signingdevice.StateReady {
		t.Fatalf("after power cycle: %s", s)
	}
	o := call(t, r.svc, req("open_transactions"))
	open, _ := o["open_transactions"].([]any)
	if len(open) != 1 || open[0] != tx {
		t.Fatalf("open transactions = %v, want [%s]", o, tx)
	}
	a = call(t, r.svc, req("finish", "tx", tx, "process_type", "Kassenbeleg-V1", "process_data", b64("b")))
	if a["class"] != "ok" || a["tx"] != tx {
		t.Fatalf("finish the held tx: %v", a)
	}
	o = call(t, r.svc, req("open_transactions"))
	if open, _ := o["open_transactions"].([]any); len(open) != 0 {
		t.Fatalf("still open: %v", o)
	}
}

// Test 2 (through the seam): exact process type and data reach the card.
func TestService_CarriesProcessDataExactly(t *testing.T) {
	r := newRig(t, true)
	r.start()
	a := call(t, r.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("first")))
	tx := a["tx"].(string)
	if a["class"] != "ok" || a["signature"] == "" || a["serial_number"] == "" || a["log_time"] == "" {
		t.Fatalf("start answer: %v", a)
	}
	var n uint64
	for _, c := range tx {
		n = n*10 + uint64(c-'0')
	}
	if d, ty, ok := r.card.ProcessData(n); !ok || string(d) != "first" || ty != "Kassenbeleg-V1" {
		t.Fatalf("card holds %q %q %v", d, ty, ok)
	}
	f := call(t, r.svc, req("finish", "tx", tx, "process_type", "Kassenbeleg-V1", "process_data", b64("second")))
	if d, _, _ := r.card.ProcessData(n); string(d) != "second" {
		t.Fatalf("finish data %q", d)
	}
	if f["signature_counter"].(float64) <= a["signature_counter"].(float64) {
		t.Fatalf("counters not monotonic: %v then %v", a["signature_counter"], f["signature_counter"])
	}
}

// Test 12 + 13: bad requests never reach the card; answers hold no secrets/paths.
func TestService_BadRequestsAndAnswerHygiene(t *testing.T) {
	r := newRig(t, true)
	r.start()
	bad := [][]byte{
		[]byte(`{"op":"format_card"}`), []byte(`not json`),
		req("start", "process_type", "x", "process_data", "!!!notbase64"),
		req("finish", "tx", "abc", "process_type", "x", "process_data", b64("x")),
		req("start", "process_type", strings.Repeat("x", 101), "process_data", b64("x")),
		[]byte(strings.Repeat(" ", signingdevice.MaxRequestBytes+1)),
	}
	for _, b := range bad {
		if m := call(t, r.svc, b); m["class"] != "error" {
			t.Fatalf("request %.40q answered %v", b, m)
		}
	}
	if _, _, ok := r.card.ProcessData(1); ok {
		t.Fatal("a bad request reached the card")
	}
	r.card.FillStorage()
	raw := r.svc.Call(bg, "p", req("start", "process_type", "x", "process_data", b64("x")))
	for _, banned := range []string{"/sim", "TSE-IO", testAdmin, testTimePIN, "0x80", "detail"} {
		if strings.Contains(string(raw), banned) {
			t.Fatalf("answer leaks %q: %s", banned, raw)
		}
	}
}

// Test 7 layer 1.
func TestService_ProcessLockSecondServiceIsInUse(t *testing.T) {
	lock := t.TempDir() + "/fiscal/signing_device.lock"
	r1 := newRig(t, true)
	r1.deps.LockPath = lock
	r1.start()
	r2 := newRig(t, true)
	r2.deps.LockPath = lock
	r2.start()
	if s := r2.svc.Status().State; s != signingdevice.StateInUse {
		t.Fatalf("second service state = %s, want in_use", s)
	}
	if r1.svc.Status().State != signingdevice.StateReady {
		t.Fatal("first service must stay ready")
	}
	r1.svc.Stop()
	r2.svc.Refresh(bg)
	if s := r2.svc.Status().State; s != signingdevice.StateReady {
		t.Fatalf("after the first released the lock: %s", s)
	}
}

func TestService_EnabledFollowsProvider(t *testing.T) {
	r := newRig(t, true)
	if signingdevice.New().Enabled(bg) {
		t.Fatal("an unstarted service must not be enabled")
	}
	r.start()
	if !r.svc.Enabled(bg) {
		t.Fatal("started + provider on must be enabled")
	}
	r.enabled.Store(false)
	if r.svc.Enabled(bg) {
		t.Fatal("provider none must disable the seam")
	}
}

// Fresh card: needs_setup, never failing.
func TestService_FreshCardNeedsSetupNotFailing(t *testing.T) {
	r := newRig(t, false)
	r.start()
	if s := r.svc.Status().State; s != signingdevice.StateNeedsSetup {
		t.Fatalf("state = %s", s)
	}
	if sets, _ := r.counts(); sets != 0 {
		t.Fatal("needs_setup must not set failing_since")
	}
}

type failOpenDev struct {
	tse.Device
	err error
}

func (d failOpenDev) Open(context.Context, string) error { return d.err }

// Mac: EPERM at open raises the permission hint (fiscal.device.fix.mac_permission).
func TestService_EPERMAtOpenSetsMacPermissionHint(t *testing.T) {
	defer signingdevice.ForceMacPermissionHint()()
	r := newRig(t, true)
	r.deps.Dev = failOpenDev{r.dev, &tse.Error{Kind: tse.KindDeviceNotFound, Op: "Open", RemainingTries: -1, Err: &os.PathError{Op: "open", Path: "x", Err: syscall.EPERM}}}
	r.start()
	if s := r.svc.Status(); !s.MacPermission || s.State != signingdevice.StateNoCard {
		t.Fatalf("status = %+v, want no_card with MacPermission", s)
	}
	r.deps.Dev = failOpenDev{r.dev, &tse.Error{Kind: tse.KindDeviceNotFound, Op: "Open", RemainingTries: -1}}
	r.svc.Stop()
	r.start()
	if r.svc.Status().MacPermission {
		t.Fatal("hint must clear when the error is not EPERM")
	}
}

// Busy at open (flock held by another program) is the in_use state.
func TestService_BusyAtOpenIsInUse(t *testing.T) {
	r := newRig(t, true)
	r.deps.Dev = failOpenDev{r.dev, &tse.Error{Kind: tse.KindBusy, Op: "Open", RemainingTries: -1, Err: cv.ErrCardInUse}}
	r.start()
	if s := r.svc.Status(); s.State != signingdevice.StateInUse || s.Kind != tse.KindBusy {
		t.Fatalf("status = %+v, want in_use/busy", s)
	}
}
