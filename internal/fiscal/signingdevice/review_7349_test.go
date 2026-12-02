//go:build tsecryptovision && tsesim

package signingdevice_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Tests added by the independent review of ut-docs#7349
// (docs/code-reviews/2026-11-29-cryptovision-core-7349.md).

// triesLeftAfterOneWrongLogin makes one deliberately wrong TimeAdmin login
// through the service's own device and returns the tries the card reports.
// A fresh counter answers 2; every wrong login made before lowers it.
func triesLeftAfterOneWrongLogin(t *testing.T, r *rig) int {
	t.Helper()
	left := -1
	err := r.svc.Maintenance(bg, "test", func(ctx context.Context, dev tse.Device) error {
		_, aerr := dev.AuthenticateUser(ctx, tse.UserTimeAdmin, tse.SecretFromString("99999999"))
		var e *tse.Error
		if errors.As(aerr, &e) {
			left = e.RemainingTries
		}
		return nil
	})
	must(t, err)
	return left
}

// R1: a stored TimeAdmin PIN the card refuses is tried exactly once. Before
// the fix every 15 s poll logged in again, so three polls blocked the PIN.
func TestService_RefusedStoredTimeAdminPINIsTriedOnceNotEveryPoll(t *testing.T) {
	r := newRig(t, true)
	r.timePIN = tse.SecretFromString("00000000") // not the card's PIN
	refused := 0
	r.deps.SetTimeAdminRefused = func() { refused++ }
	n := 0
	r.deps.Guard = &signingdevice.PinGuard{Get: func(tse.UserID) int { return n }, Set: func(_ tse.UserID, v int) { n = v }}
	r.start()
	for i := 0; i < 5; i++ {
		r.refresh()
	}
	st := r.svc.Status()
	if st.State != signingdevice.StatePinLocked || st.Kind != tse.KindNotAuthenticated {
		t.Fatalf("state = %s (%s), want pin_locked (not_authenticated)", st.State, st.Kind)
	}
	if sets, _ := r.counts(); sets != 1 {
		t.Fatalf("SetFailing called %d times, want 1", sets)
	}
	if refused != 1 || n != 1 {
		t.Fatalf("refusal recorded %d times, guard count %d; want 1 and 1", refused, n)
	}
	// One automatic wrong login + this probe = 1 try left. Less means the
	// poll kept trying.
	if left := triesLeftAfterOneWrongLogin(t, r); left != 1 {
		t.Fatalf("tries left = %d, want 1: the stored PIN was tried more than once", left)
	}
	// A person acts (new credential saved, Reload): the sync runs again.
	r.timePIN = tse.SecretFromString(testTimePIN)
	r.clk.Advance(2 * time.Second)
	r.svc.Reload(bg)
	if got := r.svc.Status().State; got != signingdevice.StateReady {
		t.Fatalf("after Reload with the right PIN: %s", got)
	}
	if n != 0 {
		t.Fatalf("guard count after a good login = %d, want 0", n)
	}
}

// R1: the refusal survives a restart (the persisted flag), so each boot does
// not spend another try.
func TestService_PersistedRefusalStopsTheLoginAfterRestart(t *testing.T) {
	r := newRig(t, true)
	r.timePIN = tse.SecretFromString("00000000")
	r.deps.TimeAdminRefused = func() bool { return true }
	r.start()
	r.refresh()
	if got := r.svc.Status().State; got != signingdevice.StatePinLocked {
		t.Fatalf("state = %s, want pin_locked", got)
	}
	if left := triesLeftAfterOneWrongLogin(t, r); left != 2 {
		t.Fatalf("tries left = %d, want 2: no automatic login may have happened", left)
	}
}

// R1: the stored PIN belongs to another card (the credential's serial differs):
// it is never sent, and the card waits for the wizard's "already set up" path.
func TestService_StoredPINOfAnotherCardIsNeverSent(t *testing.T) {
	r := newRig(t, true)
	r.timePIN = tse.SecretFromString("00000000")
	r.deps.CredentialSerial = func() string { return "00ff00ff" }
	r.start()
	for i := 0; i < 3; i++ {
		r.refresh()
	}
	if got := r.svc.Status().State; got != signingdevice.StateNeedsSetup {
		t.Fatalf("state = %s, want needs_setup", got)
	}
	if left := triesLeftAfterOneWrongLogin(t, r); left != 2 {
		t.Fatalf("tries left = %d, want 2: the foreign PIN reached the card", left)
	}
	// The export must not try it either.
	if _, err := r.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir()}, nil); !errors.Is(err, signingdevice.ErrNeedAdminPIN) {
		t.Fatalf("export = %v, want ErrNeedAdminPIN", err)
	}
	if left := triesLeftAfterOneWrongLogin(t, r); left != 1 {
		t.Fatalf("tries left = %d, want 1: the export sent the foreign PIN", left)
	}
}

// R4: a blocked Admin PIN met during an export is not a card that cannot
// sign. Before the fix it set pin_locked and failing_since until the next poll.
func TestService_AdminPINBlockedInExportDoesNotBlockSales(t *testing.T) {
	r := newRig(t, true)
	r.start()
	bad := tse.SecretFromString("11111111")
	var last error
	for i := 0; i < 4; i++ {
		_, last = r.svc.Export(bg, signingdevice.ExportOptions{Dir: t.TempDir(), AdminPIN: bad, Sure: true}, nil)
	}
	if tse.KindOf(last) != tse.KindPinBlocked {
		t.Fatalf("the Admin PIN should be blocked by now, got %v", last)
	}
	if got := r.svc.Status().State; got != signingdevice.StateReady {
		t.Fatalf("state = %s, want ready (the card still signs)", got)
	}
	if sets, _ := r.counts(); sets != 0 {
		t.Fatalf("SetFailing called %d times, want 0", sets)
	}
	a := call(t, r.svc, req("start", "process_type", "x", "process_data", b64("x")))
	if a["class"] != "ok" {
		t.Fatalf("a sale must still sign: %v", a)
	}
}

// R6: Stop waits for card use in flight (run with -race: Stop used to release
// the process lock and close the card under a concurrent Refresh).
func TestService_StopWaitsForCardUseInFlight(t *testing.T) {
	r := newRig(t, true)
	r.deps.LockPath = filepath.Join(t.TempDir(), "fiscal", "signing_device.lock")
	r.start()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				r.svc.Refresh(bg)
			}
		}
	}()
	r.svc.Stop()
	close(stop)
	wg.Wait()
	if got := r.svc.Status().State; got != signingdevice.StateOff {
		t.Fatalf("state after Stop = %s", got)
	}
}

// R5: a live shop on a driver that cannot report a self-test is refused
// BEFORE the first card write, not after the PUKs are set for good.
func TestWizard_LiveShopWithoutSelfTestWritesNothingToTheCard(t *testing.T) {
	w := newWizardRig(t)
	w.sor = true
	id, sh := w.drive(t)
	w.confirm(t, id, sh)
	if _, err := w.w.Run(bg, id); !errors.Is(err, signingdevice.ErrSelfTestNeeded) {
		t.Fatalf("err = %v, want ErrSelfTestNeeded", err)
	}
	// The card is untouched: the same wizard completes from scratch in
	// shadow mode (a PUK that was already set would refuse InitializePuk).
	w.sor = false
	id, sh = w.drive(t)
	w.confirm(t, id, sh)
	if _, err := w.w.Run(bg, id); err != nil {
		t.Fatalf("the card was written by the refused run: %v", err)
	}
}

// R7: a second owner's Start that overlaps never drops the first session.
func TestWizard_OverlappingStartDoesNotDropAnotherOwnersSession(t *testing.T) {
	r := newRig(t, false)
	r.start()
	var w *signingdevice.Wizard
	var otherID string
	nested := false
	w = signingdevice.NewWizard(signingdevice.WizardDeps{
		Svc: r.svc, Now: r.clk.Now,
		// OtherShop runs after the unlocked pre-checks and before the
		// session is stored: the window a second owner can slip into.
		OtherShop: func(string) bool {
			if nested {
				return false
			}
			nested = true
			id, _, err := w.Start(bg, "owner-B", true)
			must(t, err)
			must(t, w.SetAdminPIN(id, tse.SecretFromString(testAdmin), tse.SecretFromString(testAdmin)))
			otherID = id
			return false
		},
	})
	if _, _, err := w.Start(bg, "owner-A", true); !errors.Is(err, signingdevice.ErrSessionBusy) {
		t.Fatalf("overlapping Start = %v, want ErrSessionBusy", err)
	}
	if got := w.Owner(otherID); got != "owner-B" {
		t.Fatalf("owner-B's session was dropped (owner %q)", got)
	}
}
