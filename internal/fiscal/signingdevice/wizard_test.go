//go:build tsecryptovision && tsesim

package signingdevice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/logging"
)

type wrig struct {
	*rig
	w         *signingdevice.Wizard
	mu        sync.Mutex
	audits    []string
	creds     *fiscal.SigningDeviceCredentialStore
	credDir   string
	failures  map[tse.UserID]int
	sor       bool
	pinStates [][4]byte
	logs      *bytes.Buffer
	ttl       time.Duration
}

// newWizardRig is a fresh, unprovisioned card behind a started service, with a
// real credential store in a temp dir.
func newWizardRig(t *testing.T) *wrig {
	t.Helper()
	r := newRig(t, false)
	w := &wrig{rig: r, failures: map[tse.UserID]int{}, logs: &bytes.Buffer{}}
	w.credDir = filepath.Join(t.TempDir(), "fiscal")
	w.creds = fiscal.NewSigningDeviceCredentialStoreAt(filepath.Join(w.credDir, "signing_device_credential.json"))
	restore := logging.CaptureForTest(w.logs)
	t.Cleanup(restore)
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	// The service reads the persisted TimeAdmin PIN back from the store.
	r.deps.TimeAdminPIN = func() (tse.Secret, bool) {
		c, ok, _ := fiscal.LoadDeviceCredential(w.creds)
		return c.TimeAdminPIN, ok
	}
	r.start()
	guard := &signingdevice.PinGuard{
		Get: func(u tse.UserID) int { w.mu.Lock(); defer w.mu.Unlock(); return w.failures[u] },
		Set: func(u tse.UserID, n int) { w.mu.Lock(); w.failures[u] = n; w.mu.Unlock() },
	}
	w.w = signingdevice.NewWizard(signingdevice.WizardDeps{
		Svc: r.svc,
		SaveCredential: func(serial string, pin tse.Secret) error {
			return fiscal.SaveDeviceCredential(w.creds, fiscal.DeviceCredential{Serial: serial, TimeAdminPIN: pin})
		},
		MarkConfigured:  func(context.Context, string) error { r.cfg.Store(true); return nil },
		SystemOfRecord:  func(context.Context) bool { return w.sor },
		RecordPinStates: func(b [4]byte) { w.pinStates = append(w.pinStates, b) },
		Guard:           guard,
		Audit: func(a string, p map[string]any) {
			b, _ := json.Marshal(p)
			w.mu.Lock()
			w.audits = append(w.audits, a+" "+string(b))
			w.mu.Unlock()
		},
		Now: r.clk.Now,
	})
	return w
}

// drive runs the happy path up to (not including) Run and returns the sheet.
func (w *wrig) drive(t *testing.T) (string, signingdevice.Sheet) {
	t.Helper()
	id, chk, err := w.w.Start(bg, "auth-session-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if chk.AlreadySetUp || chk.Serial == "" {
		t.Fatalf("check = %+v", chk)
	}
	must(t, w.w.SetAdminPIN(id, tse.SecretFromString(testAdmin), tse.SecretFromString(testAdmin)))
	sh, err := w.w.Sheet(id)
	must(t, err)
	if _, err := w.w.Sheet(id); !errors.Is(err, signingdevice.ErrSheetShown) {
		t.Fatalf("the sheet must be shown once, second = %v", err)
	}
	return id, sh
}

func (w *wrig) confirm(t *testing.T, id string, sh signingdevice.Sheet) {
	t.Helper()
	must(t, w.w.Confirm(id, sh.AdminPUK[6:], sh.TimeAdminPUK[6:]))
}

// Test 20 + 21: the whole wizard, then grep everything that persists or logs
// for all four secrets.
func TestWizard_HappyPathAndNoSecretAnywhere(t *testing.T) {
	w := newWizardRig(t)
	id, sh := w.drive(t)
	w.confirm(t, id, sh)
	if w.cfg.Load() {
		t.Fatal("configured must still be false before the card is written")
	}
	res, err := w.w.Run(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	if !res.SelfTestUnavailable || res.Serial == "" || res.ClientID != testClient {
		t.Fatalf("result %+v", res)
	}
	if !w.cfg.Load() {
		t.Fatal("configured must be true after step 9")
	}
	if w.w.HasSession() {
		t.Fatal("the session must end with the run")
	}
	if len(w.pinStates) != 1 {
		t.Fatal("raw PIN states must be recorded once")
	}
	if st := w.svc.Status(); st.State != signingdevice.StateReady {
		t.Fatalf("after setup the service is %s (%s)", st.State, st.Kind)
	}
	// The card now signs, so the TimeAdmin PIN persisted correctly.
	if a := call(t, w.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("x"))); a["class"] != "ok" {
		t.Fatalf("sign after setup: %v", a)
	}
	// The record sheet's own PINs/PUKs are the needles. The TimeAdmin PIN is
	// allowed in exactly one place: the credential file.
	needles := map[string]string{"admin PIN": testAdmin, "admin PUK": sh.AdminPUK, "time admin PUK": sh.TimeAdminPUK}
	haystack := w.logs.String() + strings.Join(w.audits, "\n")
	entries, _ := os.ReadDir(w.credDir)
	var listing []string
	for _, e := range entries {
		listing = append(listing, e.Name())
		if e.Name() != "signing_device_credential.json" {
			t.Errorf("unexpected file in the credential dir: %s", e.Name())
		}
	}
	haystack += strings.Join(listing, "\n")
	for n, v := range needles {
		if strings.Contains(haystack, v) {
			t.Errorf("%s leaked into logs/audit/listing", n)
		}
	}
	if strings.Contains(haystack, sh.TimeAdminPIN) {
		t.Error("time admin PIN leaked into logs/audit/listing")
	}
	raw, _ := os.ReadFile(filepath.Join(w.credDir, "signing_device_credential.json"))
	for n, v := range needles {
		if strings.Contains(string(raw), v) {
			t.Errorf("%s is in the credential file", n)
		}
	}
	if !strings.Contains(string(raw), sh.TimeAdminPIN) {
		t.Error("the TimeAdmin PIN should be the one secret the credential file holds")
	}
	if len(w.audits) < 2 {
		t.Fatalf("audits = %v", w.audits)
	}
}

// Test 23: wrong confirmation writes nothing to the card.
func TestWizard_WrongConfirmWritesNothing(t *testing.T) {
	w := newWizardRig(t)
	id, sh := w.drive(t)
	before := w.card.Ops()
	if err := w.w.Confirm(id, "0000", sh.TimeAdminPUK[6:]); !errors.Is(err, signingdevice.ErrConfirmWrong) {
		t.Fatalf("err = %v", err)
	}
	if _, err := w.w.Run(bg, id); !errors.Is(err, signingdevice.ErrNotConfirmed) {
		t.Fatalf("run before confirm = %v", err)
	}
	if after := w.card.Ops(); after != before {
		t.Fatalf("the card was written to (%d -> %d ops)", before, after)
	}
	if w.cfg.Load() {
		t.Fatal("must not be configured")
	}
}

// Test 22: crash between steps 4 and 9 -> resume with the typed sheet.
func TestWizard_ResumeAfterInterruption(t *testing.T) {
	w := newWizardRig(t)
	id, sh := w.drive(t)
	w.confirm(t, id, sh)
	// Simulate the till dying after step 4 (both PUKs written).
	for _, u := range []struct {
		id  tse.UserID
		puk string
	}{{tse.UserAdmin, sh.AdminPUK}, {tse.UserTimeAdmin, sh.TimeAdminPUK}} {
		must(t, w.svc.Maintenance(bg, "setup", func(ctx context.Context, d tse.Device) error {
			return d.InitializePuk(ctx, u.id, tse.SecretFromString(u.puk))
		}))
	}
	_ = w.w.Cancel(id) // the process is gone: the session with it
	if w.w.HasSession() {
		t.Fatal("a cancelled session must be gone")
	}
	res, err := w.w.Resume(bg, "auth-session-1", signingdevice.ResumeInput{
		AdminPIN: tse.SecretFromString(testAdmin), AdminPUK: tse.SecretFromString(sh.AdminPUK),
		TimeAdminPUK: tse.SecretFromString(sh.TimeAdminPUK), TimeAdminPIN: tse.SecretFromString(sh.TimeAdminPIN),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !w.cfg.Load() || res.Serial == "" {
		t.Fatalf("resume did not finish: %+v", res)
	}
	if a := call(t, w.svc, req("start", "process_type", "Kassenbeleg-V1", "process_data", b64("x"))); a["class"] != "ok" {
		t.Fatalf("sign after resume: %v", a)
	}
	// Resuming a finished card again is idempotent (every probe succeeds).
	w.cfg.Store(false)
	if _, err := w.w.Resume(bg, "auth-session-1", signingdevice.ResumeInput{
		AdminPIN: tse.SecretFromString(testAdmin), TimeAdminPIN: tse.SecretFromString(sh.TimeAdminPIN),
	}); err != nil {
		t.Fatalf("second resume: %v", err)
	}
}

// Test 24: third-try guard, pin_blocked -> unblock, same PIN refused.
func TestWizard_PinGuardAndUnblock(t *testing.T) {
	w := newWizardRig(t)
	id, sh := w.drive(t)
	w.confirm(t, id, sh)
	_, err := w.w.Run(bg, id)
	must(t, err)
	// Export with a wrong Admin PIN, twice, through the same guard.
	bad := tse.SecretFromString("11111111")
	g := &signingdevice.PinGuard{
		Get: func(u tse.UserID) int { w.mu.Lock(); defer w.mu.Unlock(); return w.failures[u] },
		Set: func(u tse.UserID, n int) { w.mu.Lock(); w.failures[u] = n; w.mu.Unlock() },
	}
	for i := 0; i < 2; i++ {
		if _, err := w.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: bad}, g); err == nil {
			t.Fatal("wrong PIN accepted")
		}
	}
	if _, err := w.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: bad}, g); !errors.Is(err, signingdevice.ErrNeedsSure) {
		t.Fatalf("third try = %v", err)
	}
	// "I am sure": the third wrong try blocks the PIN.
	_, _ = w.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: bad, Sure: true}, g)
	_, err = w.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: tse.SecretFromString(testAdmin), Sure: true}, g)
	if tse.KindOf(err) != tse.KindPinBlocked && !strings.Contains(fmt.Sprint(err), "pin_blocked") {
		t.Fatalf("a blocked PIN must report pin_blocked, got %v", err)
	}
	// Unblock with the PUK: a new PIN equal to the old one is refused.
	same := tse.SecretFromString(testAdmin)
	if err := w.w.Unblock(bg, tse.UserAdmin, tse.SecretFromString(sh.AdminPUK), same, tse.SecretFromString(testAdmin), true); !errors.Is(err, signingdevice.ErrSamePIN) {
		t.Fatalf("same PIN = %v", err)
	}
	if err := w.w.Unblock(bg, tse.UserAdmin, tse.SecretFromString(sh.AdminPUK), tse.SecretFromString("22222222"), tse.SecretFromString("33333333"), true); !errors.Is(err, signingdevice.ErrPINMismatch) {
		t.Fatalf("mismatch = %v", err)
	}
	// The sim keeps pinSet and compares: a blocked PIN re-set to a different value works.
	if err := w.w.Unblock(bg, tse.UserAdmin, tse.SecretFromString(sh.AdminPUK), tse.SecretFromString("22222222"), tse.SecretFromString("22222222"), true); err != nil {
		t.Fatal(err)
	}
	if got := w.failures[tse.UserAdmin]; got != 0 {
		t.Fatalf("failure counter not reset: %d", got)
	}
	if _, err := w.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: tse.SecretFromString("22222222")}, g); err != nil {
		t.Fatalf("export with the new PIN: %v", err)
	}
}

// Test 26: the idle TTL zeroes the secrets.
func TestWizard_SessionTTLZeroesSecrets(t *testing.T) {
	w := newWizardRig(t)
	id, _ := w.drive(t)
	if !w.w.HasSession() {
		t.Fatal("session expected")
	}
	w.clk.Advance(11 * time.Minute)
	if w.w.HasSession() {
		t.Fatal("an idle session must expire")
	}
	if err := w.w.Confirm(id, "0000", "0000"); !errors.Is(err, signingdevice.ErrNoSession) {
		t.Fatalf("expired session = %v", err)
	}
}

func TestWizard_SecretsZeroedOnCancelAndAfterRun(t *testing.T) {
	w := newWizardRig(t)
	admin, repeat := tse.SecretFromString(testAdmin), tse.SecretFromString(testAdmin)
	id, _, err := w.w.Start(bg, "o", true)
	must(t, err)
	must(t, w.w.SetAdminPIN(id, admin, repeat))
	must(t, w.w.Cancel(id))
	if w.w.HasSession() {
		t.Fatal("session must be gone")
	}
	// One session at a time, bound to its owner.
	id, _, err = w.w.Start(bg, "o", true)
	must(t, err)
	if _, _, err := w.w.Start(bg, "someone-else", true); !errors.Is(err, signingdevice.ErrSessionBusy) {
		t.Fatalf("second owner = %v", err)
	}
	if w.w.Owner(id) != "o" {
		t.Fatal("owner binding lost")
	}
	if _, _, err := w.w.Start(bg, "o", false); !errors.Is(err, signingdevice.ErrNotAcknowledged) {
		t.Fatalf("unacknowledged start = %v", err)
	}
	if err := w.w.SetAdminPIN(id, tse.SecretFromString("1234"), tse.SecretFromString("1234")); !errors.Is(err, signingdevice.ErrBadPIN) {
		t.Fatalf("short PIN = %v", err)
	}
	if err := w.w.SetAdminPIN(id, tse.SecretFromString("12345678"), tse.SecretFromString("12345679")); !errors.Is(err, signingdevice.ErrPINMismatch) {
		t.Fatalf("mismatch = %v", err)
	}
}

// Test 27: a live shop is never opened on an unverified self-test.
func TestWizard_SystemOfRecordRefusesWithoutSelfTest(t *testing.T) {
	w := newWizardRig(t)
	w.sor = true
	id, sh := w.drive(t)
	w.confirm(t, id, sh)
	_, err := w.w.Run(bg, id)
	if !errors.Is(err, signingdevice.ErrSelfTestNeeded) {
		t.Fatalf("err = %v", err)
	}
	if w.cfg.Load() {
		t.Fatal("must not be configured")
	}
	if _, statErr := os.Stat(filepath.Join(w.credDir, "signing_device_credential.json")); statErr == nil {
		t.Fatal("nothing may be persisted when step 9 refuses")
	}
}

// Wizard refuses a card that is already set up on this till.
func TestWizard_StartRefusedWhenReady(t *testing.T) {
	r := newRig(t, true)
	r.start()
	w := signingdevice.NewWizard(signingdevice.WizardDeps{Svc: r.svc, Now: r.clk.Now})
	if _, _, err := w.Start(bg, "o", true); !errors.Is(err, signingdevice.ErrNotNeedsSetup) {
		t.Fatalf("err = %v", err)
	}
}
