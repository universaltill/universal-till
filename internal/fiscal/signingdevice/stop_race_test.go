//go:build tsecryptovision && tsesim

package signingdevice_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// A poll that passed its first check just before Stop must not open the card
// again, nor take the process lock, once Stop is done.
func TestService_LatePollDoesNotReopenTheCardAfterStop(t *testing.T) {
	r := newRig(t, true)
	r.deps.LockPath = filepath.Join(t.TempDir(), "fiscal", "signing_device.lock")
	r.start()
	r.svc.Stop()
	r.clk.Advance(2 * time.Second) // the close-to-open gap: a reopen would work
	r.svc.RefreshPastTheFirstCheck(bg)
	if got := r.svc.Status().State; got != signingdevice.StateOff {
		t.Fatalf("state after Stop and a late poll = %s, want off", got)
	}
	other := newRig(t, true)
	other.deps.LockPath = r.deps.LockPath
	other.start()
	defer other.svc.Stop()
	if got := other.svc.Status().State; got == signingdevice.StateInUse {
		t.Fatal("the stopped service still holds the process lock")
	}
}

// The two tests below queue work while Stop holds the card. The pause only lets
// the work reach the queue: work that comes later gets the same answer.

func TestService_MaintenanceQueuedBehindStopNeverReachesTheCard(t *testing.T) {
	r := newRig(t, true)
	r.start()
	finishStop := r.svc.HoldCard()
	called := false
	maint := make(chan error, 1)
	go func() {
		maint <- r.svc.Maintenance(bg, "test", func(context.Context, tse.Device) error { called = true; return nil })
	}()
	time.Sleep(50 * time.Millisecond)
	finishStop()
	if err := <-maint; tse.KindOf(err) != tse.KindDeviceNotFound || called {
		t.Fatalf("maintenance after Stop: err = %v, reached the card = %v", err, called)
	}
}

// A sale that met the closed card would save "failing since" for a device that
// was only switched off.
func TestService_SaleQueuedBehindStopLeavesNoFailingMark(t *testing.T) {
	r := newRig(t, true)
	r.start()
	r.mu.Lock()
	before := r.sets
	r.mu.Unlock()
	finishStop := r.svc.HoldCard()
	sale := make(chan string, 1)
	go func() { sale <- string(r.svc.Call(bg, "", []byte(`{"op":"open_transactions"}`))) }()
	time.Sleep(50 * time.Millisecond)
	finishStop()
	if a := <-sale; !strings.Contains(a, string(tse.ClassNotReady)) || !strings.Contains(a, string(tse.KindDeviceNotFound)) {
		t.Fatalf("sale call after Stop = %s, want not_ready / device_not_found", a)
	}
	if got := r.svc.Status().State; got != signingdevice.StateOff {
		t.Fatalf("state = %s, want off", got)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sets != before {
		t.Fatalf("failing marks = %d, want %d", r.sets, before)
	}
}
