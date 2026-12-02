//go:build tsesim && tsecryptovision

package sim_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/fiscal/tse/conformance"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
	"github.com/universaltill/universal-till/internal/fiscal/tse/sim"
)

var (
	bg     = context.Background()
	rigSeq atomic.Uint32
)

type rig struct {
	card *sim.Card
	clk  *sim.Clock
	drv  *cv.Driver
	path string
}

func newRig(t *testing.T, cfg cv.Config) *rig {
	t.Helper()
	clk := sim.NewClock()
	card, err := sim.New(sim.Options{Clock: clk, LiveMode: func() bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	var seq atomic.Uint32
	cfg.Opener = card.Opener()
	cfg.Now, cfg.Sleep = clk.Now, clk.Sleep
	cfg.Token = func() [4]byte {
		var tk [4]byte
		binary.BigEndian.PutUint32(tk[:], seq.Add(1))
		return tk
	}
	return &rig{card: card, clk: clk, drv: cv.New(cfg), path: fmt.Sprintf("/sim/%s/%d", t.Name(), rigSeq.Add(1))}
}

func TestConformance_Simulator(t *testing.T) {
	conformance.RunDevice(t, func(t *testing.T) *conformance.Subject {
		r := newRig(t, cv.Config{})
		return &conformance.Subject{
			Device: r.drv, Path: r.path, Controls: r.card, Fresh: true,
			Reopen: func(t *testing.T) {
				t.Helper()
				if err := r.drv.Open(bg, r.path); err != nil {
					t.Fatalf("reopen: %v", err)
				}
				t.Cleanup(func() { _ = r.drv.Close() })
			},
			AdminPIN: conformance.NewPIN("12345678"), TimeAdminPIN: conformance.NewPIN("87654321"),
			AdminPUK: conformance.NewPIN("1234567890"), TimeAdminPUK: conformance.NewPIN("0987654321"),
		}
	})
}

func TestSimulator_RefusedInLiveMode(t *testing.T) {
	if _, err := sim.New(sim.Options{LiveMode: func() bool { return true }}); tse.KindOf(err) != tse.KindSimulatorRefused {
		t.Fatalf("live mode must refuse the simulator, got %v", err)
	}
	if _, err := sim.New(sim.Options{LiveMode: func() bool { return false }}); err != nil && !tse.ReleaseBuild {
		t.Fatalf("dev build outside live mode: %v", err)
	}
	if _, err := sim.New(sim.Options{}); tse.KindOf(err) != tse.KindSimulatorRefused {
		t.Fatalf("a missing live-mode check must refuse (fail closed), got %v", err)
	}
}

func provisioned(t *testing.T, r *rig) {
	t.Helper()
	d := r.drv
	if err := d.Open(bg, r.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, u := range []tse.UserID{tse.UserAdmin, tse.UserTimeAdmin} {
		puk, pin := tse.SecretFromString("1234567890"), tse.SecretFromString("12345678")
		if err := d.InitializePuk(bg, u, puk); err != nil {
			t.Fatal(err)
		}
		if err := d.UnblockPin(bg, u, puk, pin); err != nil {
			t.Fatal(err)
		}
	}
	pin := tse.SecretFromString("12345678")
	if err := tse.WithAuth(bg, d, tse.UserAdmin, pin, func() error {
		if err := d.Initialize(bg); err != nil {
			return err
		}
		return d.RegisterClient(bg, "kasse1")
	}); err != nil {
		t.Fatal(err)
	}
	if err := tse.WithAuth(bg, d, tse.UserTimeAdmin, pin, func() error { return d.UpdateTime(bg, r.clk.Now()) }); err != nil {
		t.Fatal(err)
	}
}

func adminExport(r *rig, w *bytes.Buffer) error {
	return tse.WithAuth(bg, r.drv, tse.UserAdmin, tse.SecretFromString("12345678"), func() error { return r.drv.ExportLogMessages(bg, w) })
}

func TestSimulator_EverySignatureSerialAndExportIsMarked(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	st, err := r.drv.StartTransaction(bg, "kasse1", []byte("x"), "Kassenbeleg-V1", nil)
	if err != nil {
		t.Fatal(err)
	}
	fin, err := r.drv.FinishTransaction(bg, st.TransactionNumber, "kasse1", []byte("x"), "Kassenbeleg-V1", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range [][]byte{st.Signature, fin.Signature, st.SerialNumber, fin.SerialNumber} {
		if !bytes.Contains(v, []byte("NOT SIGNED BY A REAL TSE")) {
			t.Fatalf("unmarked value %q", v)
		}
	}
	var buf bytes.Buffer
	if err := adminExport(r, &buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("NOT SIGNED BY A REAL TSE")) {
		t.Fatal("export is not marked")
	}
	certs, _ := r.drv.ExportLoggingCertificates(bg)
	serials, _ := r.drv.ExportSerialNumbers(bg)
	if !bytes.Contains(certs, []byte("NOT SIGNED BY A REAL TSE")) || !bytes.Contains(serials, []byte("NOT SIGNED BY A REAL TSE")) {
		t.Fatal("certificates/serials not marked")
	}
	ver, ser := r.drv.Info()
	if !strings.Contains(ver, "NOT SIGNED BY A REAL TSE") || !bytes.Contains(ser, []byte("NOT SIGNED")) {
		t.Fatalf("firmware id not marked: %q %q", ver, ser)
	}
}

func TestSimulator_Deterministic(t *testing.T) {
	run := func() []byte {
		r := newRig(t, cv.Config{})
		provisioned(t, r)
		st, err := r.drv.StartTransaction(bg, "kasse1", []byte("same"), "Kassenbeleg-V1", nil)
		if err != nil {
			t.Fatal(err)
		}
		return st.Signature
	}
	if a, b := run(), run(); !bytes.Equal(a, b) {
		t.Fatalf("signatures differ between identical runs: %q vs %q", a, b)
	}
}

func TestDriver_EnforcesCloseToOpenGap(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	if err := r.drv.Close(); err != nil {
		t.Fatal(err)
	}
	before := r.clk.Now()
	if err := r.drv.Open(bg, r.path); err != nil {
		t.Fatal(err)
	}
	if waited := r.clk.Now().Sub(before); waited < 500*time.Millisecond || waited > time.Second {
		t.Fatalf("driver waited %v, want within the vendor's 500-1000 ms", waited)
	}
	if r.card.GapViolations() != 0 {
		t.Fatal("card saw a gap violation")
	}
	_ = r.drv.Close()
}

// N2 (ut-docs#7327 review): the gap belongs to the CARD, not to one Driver
// value. A new Driver for the same card (for example after the in-process
// restart a LAN flip causes) must still wait out the close-to-open gap.
func TestDriver_GapIsPerCardNotPerDriver(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	if err := r.drv.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := cv.Config{Opener: r.card.Opener(), Now: r.clk.Now, Sleep: r.clk.Sleep}
	fresh := cv.New(cfg)
	before := r.clk.Now()
	if err := fresh.Open(bg, r.path); err != nil {
		t.Fatal(err)
	}
	if waited := r.clk.Now().Sub(before); waited < 500*time.Millisecond {
		t.Fatalf("a fresh Driver for the same card waited %v, want the vendor's 500-1000 ms gap", waited)
	}
	if r.card.GapViolations() != 0 {
		t.Fatal("card saw a gap violation")
	}
	_ = fresh.Close()
}

func TestDriver_GapViolationClogsCard_IoBlocked(t *testing.T) {
	r := newRig(t, cv.Config{MinCallGap: time.Nanosecond}) // misconfigured gap
	provisioned(t, r)
	_ = r.drv.Close()
	err := r.drv.Open(bg, r.path)
	if tse.KindOf(err) != tse.KindIOBlocked {
		t.Fatalf("a clogged card must be io_blocked, got %v", err)
	}
	if !tse.FailClosed(tse.KindIOBlocked) {
		t.Fatal("io_blocked fails closed")
	}
}

func TestDriver_BusyIsRetriedThenSucceeds(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	r.card.BusyReads(3)
	if _, err := r.drv.GetStorage(bg); err != nil {
		t.Fatalf("busy must be retried: %v", err)
	}
}

func TestDriver_OwnDeadlineGivesTimeout(t *testing.T) {
	r := newRig(t, cv.Config{Timeout: 50 * time.Millisecond})
	provisioned(t, r)
	r.card.BusyReads(1 << 30)
	_, err := r.drv.GetStorage(bg)
	if tse.KindOf(err) != tse.KindTimeout {
		t.Fatalf("got %v", err)
	}
}

func TestDriver_CardTimeoutMarkerFF45(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	r.card.TimeoutNext()
	_, err := r.drv.GetStorage(bg)
	var e *tse.Error
	if !errors.As(err, &e) || e.Kind != tse.KindTimeout || e.Code != 0xFF45 || !e.Retryable {
		t.Fatalf("got %+v", err)
	}
}

func TestDriver_BadBlockIsTransportFailureAndFailsClosed(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	r.card.CorruptNext()
	_, err := r.drv.GetStorage(bg)
	if tse.KindOf(err) != tse.KindTransportFailure {
		t.Fatalf("got %v", err)
	}
	// Broken until reopened: no blind retry.
	if _, err := r.drv.GetStorage(bg); tse.KindOf(err) != tse.KindTransportFailure {
		t.Fatalf("driver must stay failed, got %v", err)
	}
}

func TestDriver_NoTSEOnVolumeIsDeviceNotFound(t *testing.T) {
	// A volume where nothing answers with the magic header.
	cfg := cv.Config{Opener: func(string, cv.FileConfig) (cv.BlockIO, error) { return &silent{}, nil }}
	d := cv.New(cfg)
	err := d.Open(bg, "/sim/silent")
	if tse.KindOf(err) != tse.KindDeviceNotFound {
		t.Fatalf("got %v", err)
	}
}

type silent struct{ last []byte }

func (s *silent) WriteBlock(p []byte) error { s.last = append([]byte(nil), p...); return nil }
func (s *silent) ReadBlock(p []byte) error  { clear(p); return nil }
func (s *silent) Close() error              { return nil }

func TestDriver_OneOwnerPerCardPath(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	other := cv.New(cv.Config{Opener: r.card.Opener(), Now: r.clk.Now, Sleep: r.clk.Sleep})
	if err := other.Open(bg, r.path); tse.KindOf(err) != tse.KindBusy {
		t.Fatalf("second owner of the same card must be refused, got %v", err)
	}
}

func TestDriver_FragmentedExportIsNotGuessed(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	r.card.FragmentNextExport(1 << 20)
	var buf bytes.Buffer
	err := adminExport(r, &buf)
	if !errors.Is(err, tse.ErrNotImplemented) {
		t.Fatalf("want ErrNotImplemented, got %v", err)
	}
	if buf.Len() != 0 {
		t.Fatal("a refused export must write nothing")
	}
	if _, err := r.drv.GetStorage(bg); err != nil {
		t.Fatalf("card must stay usable after the C4 abort: %v", err)
	}
}

func TestDriver_StubsAreTypedNotGuessed(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	d := r.drv
	checks := map[string]error{}
	_, checks["SelfTest"] = d.SelfTest(bg)
	_, checks["GetCurrentSeTime"] = d.GetCurrentSeTime(bg)
	_, checks["GetEndOfUsageDate"] = d.GetEndOfUsageDate(bg)
	checks["DeleteLogMessagesUpTo"] = d.DeleteLogMessagesUpTo(bg, 1)
	_, checks["GetLastTransactionLogMessage"] = d.GetLastTransactionLogMessage(bg)
	now := time.Now()
	checks["Export date filter"] = d.ExportFilteredTransactionLogs(bg, &bytes.Buffer{}, tse.ExportFilter{StartDate: &now})
	for name, err := range checks {
		if !errors.Is(err, tse.ErrNotImplemented) || !strings.Contains(err.Error(), "unverified") {
			t.Errorf("%s: want typed ErrNotImplemented(unverified), got %v", name, err)
		}
	}
	if err := d.DisableSecureElement(bg); tse.KindOf(err) != tse.KindNotSupported {
		t.Errorf("DisableSecureElement must be refused by default, got %v", err)
	}
}

func TestDriver_IOSize7680OnlyInCreateMode(t *testing.T) {
	r := newRig(t, cv.Config{IOSize: 7680})
	if err := r.drv.Open(bg, r.path); !errors.Is(err, tse.ErrNotImplemented) {
		t.Fatalf("ioSize 7680 in direct mode must be refused: %v", err)
	}
	r2 := newRig(t, cv.Config{IOSize: 4096, IOMode: cv.IOCreate})
	if err := r2.drv.Open(bg, r2.path); !errors.Is(err, tse.ErrNotImplemented) {
		t.Fatalf("other ioSize values stay refused: %v", err)
	}
}

func TestDriver_IOSize7680CreateModeWorksOnSimulator(t *testing.T) {
	r := newRig(t, cv.Config{IOSize: 7680, IOMode: cv.IOCreate})
	if err := r.drv.Open(bg, r.path); err != nil {
		t.Fatalf("7680 in create mode must open and Start: %v", err)
	}
	defer r.drv.Close()
}

func TestSim_RefuseNextYieldsParameterMismatch(t *testing.T) {
	r := newRig(t, cv.Config{})
	if err := r.drv.Open(bg, r.path); err != nil {
		t.Fatal(err)
	}
	defer r.drv.Close()
	r.card.RefuseNext()
	_, err := r.drv.GetPinStates(bg)
	if tse.KindOf(err) != tse.KindParameterMismatch {
		t.Fatalf("want parameter_mismatch, got %v", err)
	}
}

func TestDriver_StartFullEncodingForAndroidKnobs(t *testing.T) {
	r := newRig(t, cv.Config{MaxResult: 4096, SkipIntegrityCheck: true})
	if err := r.drv.Open(bg, r.path); err != nil {
		t.Fatalf("full Start encoding must be accepted: %v", err)
	}
	_ = r.drv.Close()
}

func TestDriver_NotifyCardRemovedFailsNextCall(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	r.drv.NotifyCardRemoved()
	if _, err := r.drv.GetStorage(bg); tse.KindOf(err) != tse.KindDisconnected {
		t.Fatalf("got %v", err)
	}
}

func TestTimeSync_AgainstSimulator(t *testing.T) {
	r := newRig(t, cv.Config{})
	provisioned(t, r)
	r.card.PowerCycle() // power-up: the TSE forgot the time and must be started again
	_ = r.drv.Close()
	if err := r.drv.Open(bg, r.path); err != nil {
		t.Fatal(err)
	}
	if _, err := r.drv.StartTransaction(bg, "kasse1", []byte("x"), "Kassenbeleg-V1", nil); tse.KindOf(err) != tse.KindClockNotSet {
		t.Fatalf("after a power cycle: %v", err)
	}
	ts := tse.NewTimeSync(r.drv, tse.TimeSyncOptions{
		TimeAdminPIN: tse.SecretFromString("12345678"), Now: r.clk.Now,
	})
	if err := ts.SyncNow(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := r.drv.StartTransaction(bg, "kasse1", []byte("x"), "Kassenbeleg-V1", nil); err != nil {
		t.Fatalf("after time sync: %v", err)
	}
}
