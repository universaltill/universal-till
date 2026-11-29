// Package conformance is the black-box device-level suite of ADR-0229
// Decision 6: RunDevice(t, factory). It runs against the in-memory simulator
// in CI and, when TSE_CONFORMANCE_PATH is set, against a real developer TSE
// (never a production card: initialisation tests are single-use).
//
// Cases that need the simulator's controls (card removal, clock, storage)
// are skipped when Subject.Controls is nil.
package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Controls are the failure-injection hooks a simulated card offers. A real
// card has none (nil).
type Controls interface {
	RemoveCard()
	InsertCard()
	PowerCycle()
	// Advance moves the simulation clock (used for the automatic logout).
	Advance(d time.Duration)
	FillStorage()
	ExpireCertificate()
	// MaxConcurrent is the highest number of simultaneously in-flight
	// commands the card ever saw; the driver must keep it at 1.
	MaxConcurrent() int
	// ProcessData returns the process data the card received for a tx.
	ProcessData(tx uint64) (data []byte, processType string, ok bool)
}

// Subject is one device under test.
type Subject struct {
	Device tse.Device
	Path   string
	// Reopen closes and reopens the device honouring the close-to-open gap.
	Reopen func(t *testing.T)
	// Controls is nil for a real card.
	Controls Controls
	// Fresh: the card is in transport state (PINs/PUKs unset, not
	// initialised). A real developer card is usually not.
	Fresh bool
	// PINs. For a fresh card the suite sets them; otherwise they must be
	// given (the PINs of the developer card).
	AdminPIN, TimeAdminPIN tse.Secret
	AdminPUK, TimeAdminPUK tse.Secret
	ClientID               string
	LogCapture             *bytes.Buffer
}

// Factory builds a fresh Subject per case.
type Factory func(t *testing.T) *Subject

// NewPIN builds a deterministic 8-digit PIN for tests.
func NewPIN(s string) tse.Secret { return tse.SecretFromString(s) }

var ctx = context.Background()

func (s *Subject) must(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// provision opens the card and, when it is fresh, sets PUKs and PINs and
// initialises it; then sets the time and registers the client.
func (s *Subject) provision(t *testing.T) {
	t.Helper()
	d := s.Device
	s.must(t, d.Open(ctx, s.Path), "Open")
	t.Cleanup(func() { _ = d.Close() })
	if s.Fresh {
		for _, u := range []struct {
			id  tse.UserID
			puk tse.Secret
			pin tse.Secret
		}{{tse.UserAdmin, s.AdminPUK, s.AdminPIN}, {tse.UserTimeAdmin, s.TimeAdminPUK, s.TimeAdminPIN}} {
			s.must(t, d.InitializePuk(ctx, u.id, u.puk), "InitializePuk "+string(u.id))
			s.must(t, d.UnblockPin(ctx, u.id, u.puk, u.pin), "set PIN "+string(u.id))
		}
		s.must(t, tse.WithAuth(ctx, d, tse.UserAdmin, s.AdminPIN, func() error { return d.Initialize(ctx) }), "Initialize")
	}
	s.must(t, tse.WithAuth(ctx, d, tse.UserTimeAdmin, s.TimeAdminPIN, func() error { return d.UpdateTime(ctx, time.Now()) }), "UpdateTime")
	if s.Fresh {
		s.must(t, tse.WithAuth(ctx, d, tse.UserAdmin, s.AdminPIN, func() error { return d.RegisterClient(ctx, s.ClientID) }), "RegisterClient")
	}
}

// adminExport exports as Admin: which role a real card needs for export is
// not stated in the public pages (ADR-0229 open item), so the suite uses the
// strongest one.
func (s *Subject) adminExport(w *bytes.Buffer) error {
	return tse.WithAuth(ctx, s.Device, tse.UserAdmin, s.AdminPIN, func() error { return s.Device.ExportLogMessages(ctx, w) })
}

func wantKind(t *testing.T, err error, k tse.Kind) {
	t.Helper()
	if got := tse.KindOf(err); got != k {
		t.Fatalf("want kind %s, got %q (%v)", k, got, err)
	}
}

// RunDevice runs every case against a fresh Subject from f.
func RunDevice(t *testing.T, f Factory) {
	cases := []struct {
		name string
		fn   func(t *testing.T, s *Subject)
	}{
		{"LifecycleAndIllegalOrders", caseLifecycle},
		{"PinPukPaths", casePinPuk},
		{"AutomaticLogoutPerUser", caseAutoLogout},
		{"TimeNotSetRefusal", caseTimeNotSet},
		{"TimeResync", caseTimeResync},
		{"StartUpdateFinishExactProcessData", caseTransaction},
		{"SignatureCounterMonotonic", caseCounterMonotonic},
		{"OpenTransactionsAfterCrash", caseCrashRecovery},
		{"ExportIntegrity", caseExport},
		{"DeleteRefusedBeforeExport", caseDeleteBeforeExport},
		{"StorageFull", caseStorageAndExpiry},
		{"CertificateExpiry", caseExpiry},
		{"CardRemovalFailsClosed", caseCardRemoval},
		{"SingleOwnerSerialisation", caseSerialisation},
		{"NoSecretInErrorsOrLogs", caseNoSecrets},
		{"CapabilitiesAreHonest", caseCapabilities},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := f(t)
			if s.ClientID == "" {
				s.ClientID = "kasse1"
			}
			c.fn(t, s)
		})
	}
}

func needFresh(t *testing.T, s *Subject) {
	t.Helper()
	if !s.Fresh {
		t.Skip("needs a card in transport state (single-use on a real card)")
	}
}

func needControls(t *testing.T, s *Subject) {
	t.Helper()
	if s.Controls == nil {
		t.Skip("needs simulator controls (do it by hand on hardware)")
	}
}

func caseLifecycle(t *testing.T, s *Subject) {
	d := s.Device
	_, err := d.Health(ctx)
	wantKind(t, err, tse.KindDeviceNotFound) // not open: fail closed
	err = d.Open(ctx, s.Path)
	s.must(t, err, "Open")
	t.Cleanup(func() { _ = d.Close() })
	wantKind(t, d.Open(ctx, s.Path), tse.KindInvalidRequest) // double open
	h, err := d.Health(ctx)
	s.must(t, err, "Health")
	if !h.Connected {
		t.Fatal("Health.Connected must be true on an open card")
	}
	if s.Fresh {
		if h.LifeCycle != tse.LifeCycleNotInitialized {
			t.Fatalf("fresh card life cycle %q", h.LifeCycle)
		}
		// Initialize without Admin login is refused.
		wantKind(t, d.Initialize(ctx), tse.KindNotAuthenticated)
		// Transactions before initialisation are refused.
		_, err = d.StartTransaction(ctx, s.ClientID, nil, "Kassenbeleg-V1", nil)
		if k := tse.KindOf(err); k != tse.KindNotInitialized && k != tse.KindClientNotRegistered {
			t.Fatalf("StartTransaction before Initialize: %v", err)
		}
	}
	s.must(t, d.Close(), "Close")
	s.Reopen(t)
	if _, err := d.Health(ctx); err != nil {
		t.Fatalf("Health after reopen: %v", err)
	}
}

func casePinPuk(t *testing.T, s *Subject) {
	needFresh(t, s)
	needControls(t, s)
	d := s.Device
	s.must(t, d.Open(ctx, s.Path), "Open")
	t.Cleanup(func() { _ = d.Close() })
	st, err := d.GetPinStates(ctx)
	s.must(t, err, "GetPinStates")
	_ = st
	// PIN before PUK is not possible.
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, s.AdminPIN)
	if err == nil {
		t.Fatal("authentication must fail while PIN is in transport state")
	}
	s.must(t, d.InitializePuk(ctx, tse.UserAdmin, s.AdminPUK), "InitializePuk")
	s.must(t, d.UnblockPin(ctx, tse.UserAdmin, s.AdminPUK, s.AdminPIN), "set PIN")
	// Wrong PIN: tries count down, third wrong blocks, PUK unblocks.
	bad := NewPIN("00000000")
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, bad)
	wantKind(t, err, tse.KindNotAuthenticated)
	var e *tse.Error
	if !errors.As(err, &e) || e.RemainingTries != 2 {
		t.Fatalf("remaining tries after 1st wrong PIN: %+v", e)
	}
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, bad)
	wantKind(t, err, tse.KindNotAuthenticated)
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, bad)
	wantKind(t, err, tse.KindNotAuthenticated)
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, s.AdminPIN) // right PIN, but blocked
	wantKind(t, err, tse.KindPinBlocked)
	// New PIN must differ from the old one.
	if err := d.UnblockPin(ctx, tse.UserAdmin, s.AdminPUK, s.AdminPIN); err == nil {
		t.Fatal("unblocking to the same PIN must fail")
	}
	np := NewPIN("11223344")
	s.must(t, d.UnblockPin(ctx, tse.UserAdmin, s.AdminPUK, np), "unblock")
	res, err := d.AuthenticateUser(ctx, tse.UserAdmin, np)
	s.must(t, err, "login with new PIN")
	if res.RemainingTries != 3 {
		t.Fatalf("tries after success: %d", res.RemainingTries)
	}
	// Wrong-length secrets never reach the wire.
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, NewPIN("123"))
	wantKind(t, err, tse.KindInvalidRequest)
}

func caseAutoLogout(t *testing.T, s *Subject) {
	needControls(t, s)
	s.provision(t)
	d := s.Device
	_, err := d.AuthenticateUser(ctx, tse.UserTimeAdmin, s.TimeAdminPIN)
	s.must(t, err, "login")
	s.Controls.Advance(1 * time.Second)
	s.must(t, d.UpdateTime(ctx, time.Now()), "UpdateTime within the session")
	s.Controls.Advance(3 * time.Second) // TimeAdmin session: 2 s (sample-code comment)
	wantKind(t, d.UpdateTime(ctx, time.Now()), tse.KindNotAuthenticated)
	// The driver's own retry path recovers: WithAuth logs in again per call.
	s.must(t, tse.WithAuth(ctx, d, tse.UserTimeAdmin, s.TimeAdminPIN, func() error { return d.UpdateTime(ctx, time.Now()) }), "WithAuth")
	// Admin outlives TimeAdmin.
	_, err = d.AuthenticateUser(ctx, tse.UserAdmin, s.AdminPIN)
	s.must(t, err, "admin login")
	s.Controls.Advance(5 * time.Second)
	s.must(t, d.LockTransactionLogging(ctx), "Admin still logged in after 5 s")
	s.must(t, d.UnlockTransactionLogging(ctx), "unlock")
}

func caseTimeNotSet(t *testing.T, s *Subject) {
	needFresh(t, s)
	d := s.Device
	s.must(t, d.Open(ctx, s.Path), "Open")
	t.Cleanup(func() { _ = d.Close() })
	for _, u := range []struct {
		id       tse.UserID
		puk, pin tse.Secret
	}{{tse.UserAdmin, s.AdminPUK, s.AdminPIN}, {tse.UserTimeAdmin, s.TimeAdminPUK, s.TimeAdminPIN}} {
		s.must(t, d.InitializePuk(ctx, u.id, u.puk), "puk")
		s.must(t, d.UnblockPin(ctx, u.id, u.puk, u.pin), "pin")
	}
	s.must(t, tse.WithAuth(ctx, d, tse.UserAdmin, s.AdminPIN, func() error {
		if err := d.Initialize(ctx); err != nil {
			return err
		}
		return d.RegisterClient(ctx, s.ClientID)
	}), "initialize + register")
	_, err := d.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	wantKind(t, err, tse.KindClockNotSet)
	s.must(t, tse.WithAuth(ctx, d, tse.UserTimeAdmin, s.TimeAdminPIN, func() error { return d.UpdateTime(ctx, time.Now()) }), "UpdateTime")
	if _, err := d.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil); err != nil {
		t.Fatalf("after the time is set: %v", err)
	}
}

func caseTimeResync(t *testing.T, s *Subject) {
	s.provision(t)
	d := s.Device
	for i := 0; i < 2; i++ {
		s.must(t, tse.WithAuth(ctx, d, tse.UserTimeAdmin, s.TimeAdminPIN, func() error { return d.UpdateTime(ctx, time.Now()) }), "resync")
	}
	v, err := d.GetTimeSyncVariant(ctx)
	s.must(t, err, "GetTimeSyncVariant")
	if v != tse.TimeSyncUnixTime {
		t.Fatalf("variant %q", v)
	}
}

func caseTransaction(t *testing.T, s *Subject) {
	s.provision(t)
	d := s.Device
	pd, pt := []byte("Beleg^0.00_2.55_0.00_0.00_0.00^2.55:Bar"), "Kassenbeleg-V1"
	st, err := d.StartTransaction(ctx, s.ClientID, pd, pt, nil)
	s.must(t, err, "Start")
	if st.TransactionNumber == 0 || st.SignatureCounter == 0 || len(st.Signature) == 0 || len(st.SerialNumber) == 0 {
		t.Fatalf("start evidence incomplete: %+v", st)
	}
	up, err := d.UpdateTransaction(ctx, st.TransactionNumber, s.ClientID, []byte("upd"), pt)
	s.must(t, err, "Update")
	if up.SignatureCounter <= st.SignatureCounter {
		t.Fatal("update counter must grow")
	}
	fin, err := d.FinishTransaction(ctx, st.TransactionNumber, s.ClientID, pd, pt, nil)
	s.must(t, err, "Finish")
	if fin.SignatureCounter <= up.SignatureCounter {
		t.Fatal("finish counter must grow")
	}
	if s.Controls != nil {
		got, gotType, ok := s.Controls.ProcessData(st.TransactionNumber)
		if !ok || !bytes.Equal(got, pd) || gotType != pt {
			t.Fatalf("card received %q/%q (ok=%v), want %q/%q", got, gotType, ok, pd, pt)
		}
	}
	open, err := d.GetOpenTransactions(ctx)
	s.must(t, err, "GetOpenTransactions")
	for _, n := range open {
		if n == st.TransactionNumber {
			t.Fatal("finished transaction still open")
		}
	}
	// Finishing it again is refused.
	_, err = d.FinishTransaction(ctx, st.TransactionNumber, s.ClientID, pd, pt, nil)
	wantKind(t, err, tse.KindNoTransaction)
}

func caseCounterMonotonic(t *testing.T, s *Subject) {
	s.provision(t)
	d := s.Device
	var last uint64
	for i := 0; i < 5; i++ {
		st, err := d.StartTransaction(ctx, s.ClientID, []byte(fmt.Sprint(i)), "Kassenbeleg-V1", nil)
		s.must(t, err, "Start")
		if st.SignatureCounter <= last {
			t.Fatalf("counter %d not above %d", st.SignatureCounter, last)
		}
		last = st.SignatureCounter
		fin, err := d.FinishTransaction(ctx, st.TransactionNumber, s.ClientID, []byte("f"), "Kassenbeleg-V1", nil)
		s.must(t, err, "Finish")
		last = fin.SignatureCounter
	}
	c, err := d.GetCurrentLoggingSignatureCounters(ctx)
	s.must(t, err, "counters")
	if c.Max < last {
		t.Fatalf("max counter %d below last signature counter %d", c.Max, last)
	}
}

func caseCrashRecovery(t *testing.T, s *Subject) {
	s.provision(t)
	d := s.Device
	st, err := d.StartTransaction(ctx, s.ClientID, []byte("sale"), "Kassenbeleg-V1", nil)
	s.must(t, err, "Start")
	// "Crash": the host goes away without Finish. On the next open the
	// provider reconciles from GetOpenTransactions.
	if s.Controls != nil {
		s.Controls.PowerCycle()
	}
	_ = d.Close() // best effort: the card lost power
	s.Reopen(t)
	open, err := d.GetOpenTransactions(ctx)
	s.must(t, err, "GetOpenTransactions")
	found := false
	for _, n := range open {
		found = found || n == st.TransactionNumber
	}
	if !found {
		t.Fatalf("open transaction %d lost: %v", st.TransactionNumber, open)
	}
	isOpen, err := d.GetTransactionState(ctx, st.TransactionNumber)
	s.must(t, err, "GetTransactionState")
	if !isOpen {
		t.Fatal("GetTransactionState disagrees with GetOpenTransactions")
	}
}

func tarLooksComplete(t *testing.T, b []byte) {
	t.Helper()
	if len(b) < 1024 || len(b)%512 != 0 {
		t.Fatalf("TAR of %d bytes is not a whole number of 512-byte blocks with an end marker", len(b))
	}
	if !bytes.Equal(b[len(b)-1024:], make([]byte, 1024)) {
		t.Fatal("TAR must end with two zero blocks (EndOfTAR)")
	}
}

func caseExport(t *testing.T, s *Subject) {
	s.provision(t)
	d := s.Device
	st, err := d.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	s.must(t, err, "Start")
	_, err = d.FinishTransaction(ctx, st.TransactionNumber, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	s.must(t, err, "Finish")
	var buf bytes.Buffer
	err = s.adminExport(&buf)
	if errors.Is(err, tse.ErrNotImplemented) {
		t.Skipf("export not implemented: %v", err)
	}
	s.must(t, err, "ExportLogMessages")
	tarLooksComplete(t, buf.Bytes())
	// Read-back: a second export of the same range is byte-identical.
	var again bytes.Buffer
	s.must(t, s.adminExport(&again), "second export")
	if !bytes.Equal(buf.Bytes(), again.Bytes()) {
		t.Fatal("two exports of an unchanged log differ")
	}
	certs, err := d.ExportLoggingCertificates(ctx)
	s.must(t, err, "certificates")
	serials, err := d.ExportSerialNumbers(ctx)
	s.must(t, err, "serials")
	if len(certs) == 0 || len(serials) < 32 {
		t.Fatalf("certs=%d serials=%d", len(certs), len(serials))
	}
}

func caseDeleteBeforeExport(t *testing.T, s *Subject) {
	needControls(t, s) // a real card would lose log data if this ever passed
	s.provision(t)
	d := s.Device
	st, err := d.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	s.must(t, err, "Start")
	_, err = d.FinishTransaction(ctx, st.TransactionNumber, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	s.must(t, err, "Finish")
	err = tse.WithAuth(ctx, d, tse.UserAdmin, s.AdminPIN, func() error { return d.DeleteLogMessages(ctx) })
	wantKind(t, err, tse.KindUnexportedData)
	var buf bytes.Buffer
	s.must(t, s.adminExport(&buf), "export")
	s.must(t, tse.WithAuth(ctx, d, tse.UserAdmin, s.AdminPIN, func() error { return d.DeleteLogMessages(ctx) }), "delete after export")
}

func caseStorageAndExpiry(t *testing.T, s *Subject) {
	needControls(t, s)
	s.provision(t)
	d := s.Device
	s.Controls.FillStorage()
	_, err := d.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	wantKind(t, err, tse.KindStorageFull)
	if !tse.FailClosed(tse.KindStorageFull) {
		t.Fatal("storage_full must fail closed")
	}
	h, err := d.Health(ctx)
	s.must(t, err, "Health")
	if h.StorageAvailable != 0 {
		t.Fatalf("available %d", h.StorageAvailable)
	}
}

func caseExpiry(t *testing.T, s *Subject) {
	needControls(t, s)
	s.provision(t)
	s.Controls.ExpireCertificate()
	_, err := s.Device.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	wantKind(t, err, tse.KindCertificateExpired)
	if !tse.FailClosed(tse.KindCertificateExpired) {
		t.Fatal("certificate_expired must fail closed")
	}
}

func caseCardRemoval(t *testing.T, s *Subject) {
	needControls(t, s)
	s.provision(t)
	d := s.Device
	s.Controls.RemoveCard()
	_, err := d.GetStorage(ctx)
	if k := tse.KindOf(err); !tse.FailClosed(k) || k != tse.KindDisconnected {
		t.Fatalf("removed card: want disconnected, got %v", err)
	}
	h, _ := d.Health(ctx)
	if h.Connected {
		t.Fatal("Health must not claim a connection")
	}
	_, err = d.StartTransaction(ctx, s.ClientID, []byte("x"), "Kassenbeleg-V1", nil)
	wantKind(t, err, tse.KindDisconnected)
	// Re-inserting is not enough: the next call still fails until reopened.
	s.Controls.InsertCard()
	_, err = d.GetStorage(ctx)
	wantKind(t, err, tse.KindDisconnected)
	_ = d.Close()
	s.Reopen(t)
	if _, err := d.GetStorage(ctx); err != nil {
		t.Fatalf("after reopen: %v", err)
	}
}

func caseSerialisation(t *testing.T, s *Subject) {
	s.provision(t)
	d := s.Device
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		// goroutine-recover:allow test-harness goroutine in a conformance suite: a panic here is a driver defect and must fail the run loudly, not be logged and swallowed
		go func() {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				if _, err := d.GetStorage(ctx); err != nil {
					errs <- err
					return
				}
				if _, err := d.GetOpenTransactions(ctx); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent call failed: %v", err)
	}
	if s.Controls != nil && s.Controls.MaxConcurrent() != 1 {
		t.Fatalf("card saw %d concurrent commands, want 1", s.Controls.MaxConcurrent())
	}
}

func caseNoSecrets(t *testing.T, s *Subject) {
	needFresh(t, s)
	needControls(t, s)
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	s.provision(t)
	d := s.Device
	_, err := d.AuthenticateUser(ctx, tse.UserAdmin, NewPIN("00000000"))
	if err == nil {
		t.Fatal("wrong PIN must fail")
	}
	for _, text := range []string{
		err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), buf.String(),
		fmt.Sprintf("%v %v %v %v", s.AdminPIN, s.AdminPUK, s.TimeAdminPIN, s.TimeAdminPUK),
		fmt.Sprintf("%#v %+v", s.AdminPIN, s.AdminPUK),
	} {
		for _, secret := range []tse.Secret{s.AdminPIN, s.AdminPUK, s.TimeAdminPIN, s.TimeAdminPUK, NewPIN("00000000")} {
			if strings.Contains(text, string(secret.Reveal())) {
				t.Fatalf("secret leaked in %q", text)
			}
		}
	}
	if s.LogCapture != nil && s.LogCapture.Len() > 0 {
		for _, secret := range []tse.Secret{s.AdminPIN, s.AdminPUK, s.TimeAdminPIN, s.TimeAdminPUK} {
			if strings.Contains(s.LogCapture.String(), string(secret.Reveal())) {
				t.Fatal("secret in captured log")
			}
		}
	}
}

func caseCapabilities(t *testing.T, s *Subject) {
	c := s.Device.Capabilities()
	if c.NeedsExclusiveAccess.Value != true || c.MaxClients <= 0 || c.MinCallGap < 500*time.Millisecond || c.MinCallGap > time.Second {
		t.Fatalf("capabilities: %+v", c)
	}
	if c.CanSignOffline.Verified {
		t.Fatal("can_sign_offline must stay unverified until a shadow test on a real card is recorded")
	}
}
