package tse

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testPIN = "93817264"

func TestSecret_NeverFormatsOrLogsValue(t *testing.T) {
	s := SecretFromString(testPIN)
	var buf bytes.Buffer
	lg := slog.New(slog.NewJSONHandler(&buf, nil))
	lg.Info("login", "pin", s, "grp", slog.GroupValue(slog.Any("p", s)))
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	log.Printf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s)
	log.Println(s, &s, []Secret{s}, map[string]Secret{"k": s})
	j, _ := json.Marshal(struct{ PIN Secret }{s})
	buf.Write(j)
	buf.WriteString(fmt.Sprint(&Error{Kind: KindNotAuthenticated, Op: "x", Detail: fmt.Sprint(s)}))
	if strings.Contains(buf.String(), testPIN) {
		t.Fatalf("PIN leaked into log output: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "[REDACTED]") {
		t.Fatalf("expected redaction marker in %q", buf.String())
	}
	if string(s.Reveal()) != testPIN {
		t.Fatal("Reveal must still return the value for the wire encoder")
	}
	s.Zero()
	if !s.IsZero() {
		t.Fatal("Zero should empty the secret")
	}
}

func TestFromTransportCode_Table(t *testing.T) {
	cases := map[int]Kind{
		0x8000: KindTransportFailure, 0x8005: KindStorageFull, 0x8006: KindDisabled,
		0x8007: KindNotAuthorized, 0x8008: KindNotAuthenticated, 0x8009: KindNotInitialized,
		0x800D: KindCertificateExpired, 0x800E: KindNoTransaction, 0x8011: KindClockNotSet,
		0x8017: KindUnexportedData, 0x8018: KindParameterMismatch, 0x801B: KindDisabled,
		0x801C: KindTransportFailure, 0x801D: KindNoStartup, 0x801E: KindStorageFull,
		0x801F: KindSelfTestFailed, 0x4005: KindTransportFailure, 0x40FF: KindTransportFailure,
		0x8FFF: KindDeviceError,
	}
	for code, want := range cases {
		if got := FromTransportCode(code); got != want {
			t.Errorf("code 0x%04X: got %s, want %s", code, got, want)
		}
	}
	e := NewTransportError("op", 0x8008)
	if e.Code != 0x8008 || e.Kind != KindNotAuthenticated {
		t.Fatalf("unexpected %+v", e)
	}
}

func TestError_IsNotImplemented(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", NotImplemented("GetCurrentSeTime", "no TL command"))
	if !errors.Is(err, ErrNotImplemented) {
		t.Fatal("errors.Is(ErrNotImplemented) must match")
	}
	if KindOf(err) != KindNotImplemented {
		t.Fatalf("KindOf = %q", KindOf(err))
	}
	if errors.Is(NewTransportError("x", 0x8007), ErrNotImplemented) {
		t.Fatal("not_authorized must not match ErrNotImplemented")
	}
	if !errors.Is(NewTransportError("x", 0x8007), &Error{Kind: KindNotAuthorized}) {
		t.Fatal("kind-only target should match")
	}
}

func TestFailClosed(t *testing.T) {
	for _, k := range []Kind{KindDisconnected, KindDeviceNotFound, KindStorageFull, KindPinBlocked, KindClockImplausible} {
		if !FailClosed(k) {
			t.Errorf("%s must fail closed", k)
		}
	}
	if FailClosed(KindBusy) || FailClosed(KindNoTransaction) {
		t.Error("busy / no_transaction are not hard-gate states")
	}
}

func TestFlag_EffectiveNeedsVerified(t *testing.T) {
	if (Flag{Value: true}).Effective() {
		t.Fatal("unverified claim must read false")
	}
	if !(Flag{Value: true, Verified: true}).Effective() {
		t.Fatal("verified true must read true")
	}
}

// fakeAuth records the sequence of auth calls.
type fakeAuth struct {
	Device
	mu      sync.Mutex
	calls   []string
	authErr error
}

func (f *fakeAuth) AuthenticateUser(_ context.Context, u UserID, _ Secret) (AuthResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "auth:"+string(u))
	return AuthResult{RemainingTries: 3}, f.authErr
}
func (f *fakeAuth) LogOut(_ context.Context, u UserID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "logout:"+string(u))
	return nil
}

func TestWithAuth_AuthenticatesPerOperationAndAlwaysLogsOut(t *testing.T) {
	f := &fakeAuth{}
	pin := SecretFromString(testPIN)
	err := WithAuth(context.Background(), f, UserTimeAdmin, pin, func() error {
		f.calls = append(f.calls, "op")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "auth:TimeAdmin,op,logout:TimeAdmin" {
		t.Fatalf("sequence %s", got)
	}
	// op fails: logout still runs.
	f.calls = nil
	boom := errors.New("boom")
	if err := WithAuth(context.Background(), f, UserTimeAdmin, pin, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
	if f.calls[len(f.calls)-1] != "logout:TimeAdmin" {
		t.Fatalf("no logout after failure: %v", f.calls)
	}
}

func TestWithAuth_RetriesOnceOnAuthExpiredOnly(t *testing.T) {
	f := &fakeAuth{}
	pin := SecretFromString(testPIN)
	n := 0
	err := WithAuth(context.Background(), f, UserAdmin, pin, func() error {
		n++
		if n == 1 {
			return &Error{Kind: KindAuthExpired, Op: "x", RemainingTries: -1}
		}
		return nil
	})
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	n = 0
	err = WithAuth(context.Background(), f, UserAdmin, pin, func() error {
		n++
		return &Error{Kind: KindAuthExpired, Op: "x", RemainingTries: -1}
	})
	if KindOf(err) != KindAuthExpired || n != 2 {
		t.Fatalf("must retry exactly once; n=%d err=%v", n, err)
	}
}

func TestWithAuth_PinBlockedStopsAllRetries(t *testing.T) {
	f := &fakeAuth{authErr: &Error{Kind: KindPinBlocked, Op: "AuthenticateUser", RemainingTries: 0}}
	n := 0
	err := WithAuth(context.Background(), f, UserAdmin, SecretFromString(testPIN), func() error { n++; return nil })
	if KindOf(err) != KindPinBlocked || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("pin_blocked must stop retries, calls=%v", f.calls)
	}
}

type fakeClockDev struct {
	Device
	fakeAuth
	updates []time.Time
	updErr  error
}

func (d *fakeClockDev) AuthenticateUser(ctx context.Context, u UserID, p Secret) (AuthResult, error) {
	return d.fakeAuth.AuthenticateUser(ctx, u, p)
}
func (d *fakeClockDev) LogOut(ctx context.Context, u UserID) error { return d.fakeAuth.LogOut(ctx, u) }
func (d *fakeClockDev) UpdateTime(_ context.Context, t time.Time) error {
	d.updates = append(d.updates, t)
	d.fakeAuth.calls = append(d.fakeAuth.calls, "update")
	return d.updErr
}

func TestTimeSync_SyncsOnStartThenEveryInterval(t *testing.T) {
	dev := &fakeClockDev{}
	var nowSec atomic.Int64
	nowSec.Store(1_700_000_000)
	now := time.Unix(nowSec.Load(), 0)
	ticks := make(chan time.Time)
	var waits []time.Duration
	s := NewTimeSync(dev, TimeSyncOptions{
		TimeAdminPIN: SecretFromString(testPIN),
		Now:          func() time.Time { return time.Unix(nowSec.Load(), 0) },
		After:        func(d time.Duration) <-chan time.Time { waits = append(waits, d); return ticks },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	ticks <- now // first interval elapsed
	nowSec.Add(1800)
	ticks <- now
	cancel()
	<-done
	if len(dev.updates) < 3 {
		t.Fatalf("want sync at power-up + 2 ticks, got %d", len(dev.updates))
	}
	for _, w := range waits {
		if w != 1800*time.Second {
			t.Fatalf("interval %v", w)
		}
	}
	if !strings.HasPrefix(strings.Join(dev.fakeAuth.calls, ","), "auth:TimeAdmin,update,logout:TimeAdmin") {
		t.Fatalf("TimeAdmin auth per operation expected: %v", dev.fakeAuth.calls)
	}
}

func TestTimeSync_RefusesClockGoingBackwards(t *testing.T) {
	dev := &fakeClockDev{}
	now := time.Unix(1_700_000_000, 0)
	s := NewTimeSync(dev, TimeSyncOptions{TimeAdminPIN: SecretFromString(testPIN), Now: func() time.Time { return now }})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-time.Hour)
	err := s.SyncNow(context.Background())
	if KindOf(err) != KindClockImplausible {
		t.Fatalf("got %v", err)
	}
	if len(dev.updates) != 1 {
		t.Fatal("must not push an implausible time")
	}
	// also earlier than the last signed time
	s.NoteSigned(time.Unix(1_800_000_000, 0))
	now = time.Unix(1_700_000_100, 0)
	if KindOf(s.SyncNow(context.Background())) != KindClockImplausible {
		t.Fatal("time before last signed time must be implausible")
	}
}

func TestTimeSync_FailureIsReportedNotSwallowed(t *testing.T) {
	dev := &fakeClockDev{updErr: &Error{Kind: KindDisconnected, Op: "UpdateTime", RemainingTries: -1}}
	s := NewTimeSync(dev, TimeSyncOptions{TimeAdminPIN: SecretFromString(testPIN), Now: time.Now})
	if KindOf(s.SyncNow(context.Background())) != KindDisconnected {
		t.Fatal("device error must surface")
	}
	if s.LastError() == nil {
		t.Fatal("LastError should hold the failure")
	}
}

// I7: device sleep stops the monotonic clock, so wall time runs ahead of it
// after a doze. That must re-base, never latch clock_implausible forever.
func TestTimeSync_RecoversAfterDeviceSleep(t *testing.T) {
	dev := &fakeClockDev{}
	wall := time.Unix(1_700_000_000, 0)
	var mono time.Duration
	s := NewTimeSync(dev, TimeSyncOptions{
		TimeAdminPIN: SecretFromString(testPIN),
		Now:          func() time.Time { return wall },
		Mono:         func() time.Duration { return mono },
	})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The tablet dozes for 3 hours: wall +3h, monotonic +30 s.
	wall = wall.Add(3 * time.Hour)
	mono += 30 * time.Second
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatalf("a sleep gap must re-base, got %v", err)
	}
	if s.LastError() != nil {
		t.Fatalf("LastError after recovery = %v", s.LastError())
	}
	// And it keeps working on the next ticks (no latch).
	wall = wall.Add(30 * time.Minute)
	mono += 30 * time.Minute
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatalf("next tick after the gap: %v", err)
	}
	if len(dev.updates) != 3 {
		t.Fatalf("updates = %d, want 3 (every sync pushed)", len(dev.updates))
	}
	// Backwards is still refused after a re-base.
	wall = wall.Add(-time.Hour)
	if KindOf(s.SyncNow(context.Background())) != KindClockImplausible {
		t.Fatal("a clock going backwards is still implausible")
	}
}

// I6: a Secret in an UNEXPORTED field (fmt cannot call methods through it)
// must not print its bytes.
type secretHolder struct{ pin Secret }
type timeSyncHolder struct{ opt TimeSyncOptions }

// leaksPIN reports whether a formatted string carries the PIN where it can
// only mean the PIN. A bare "0x39" must NOT match: %v of a Secret prints a
// *secretBox pointer, and a heap address such as 0x3981e62b6630 starts with
// it (#7637).
func leaksPIN(s string) bool {
	for _, m := range []string{
		testPIN, hex.EncodeToString([]byte(testPIN)),
		"57 51 56", "39 33 38", "0x39 0x33", "0x39, 0x33", "0x39,0x33", "[]byte{",
	} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// Pins the #7637 false positive (pointer text) and that real leaks are still caught.
func TestLeaksPIN_Matcher(t *testing.T) {
	for _, s := range []string{"{p:0x3981e62b6630}", "&{0x39}", "0xc000123456"} {
		if leaksPIN(s) {
			t.Errorf("false positive on pointer text %q", s)
		}
	}
	for _, s := range []string{
		"[]byte{0x39, 0x33, 0x38}", // top-level []byte (nested in a struct it prints []uint8{...}, caught by "0x39, 0x33")
		"[0x39,0x33]", fmt.Sprintf("% x", []byte(testPIN)), fmt.Sprintf("% #x", []byte(testPIN)),
		"main.X{b:[]uint8{0x39, 0x33}}", "[57 51 56 49]", "pin=93817264",
		"3933383137323634", "main.X{b:[]byte{1}}",
	} {
		if !leaksPIN(s) {
			t.Errorf("real leak sample not caught: %q", s)
		}
	}
}

func TestSecret_UnexportedFieldDoesNotLeak(t *testing.T) {
	h := secretHolder{pin: SecretFromString(testPIN)}
	o := &timeSyncHolder{opt: TimeSyncOptions{TimeAdminPIN: SecretFromString(testPIN)}}
	ts := NewTimeSync(nil, o.opt)
	for _, s := range []string{
		fmt.Sprintf("%v", h), fmt.Sprintf("%+v", h), fmt.Sprintf("%#v", h),
		fmt.Sprintf("%v", o), fmt.Sprintf("%+v", o), fmt.Sprintf("%#v", o),
		fmt.Sprintf("%v", ts), fmt.Sprintf("%+v", ts), fmt.Sprintf("%#v", ts), ts.String(),
	} {
		if leaksPIN(s) {
			t.Errorf("PIN bytes leaked through an unexported field: %s", s)
		}
	}
}
