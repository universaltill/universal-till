package pages

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8701: every install of a new version (the nightly one, an
// additional till's follow, "Install now", "Update and close") waits for the
// same idle rule as a payment plugin switch (ADR-0287): no sale, no payment,
// no refund, no fiscal signature, no end of day.

func idleDeps(t *testing.T) *common.Deps {
	t.Helper()
	d := newTillRestartHarness(t).d
	d.SwitchGate = newSwitchGate()
	if !autoUpdateIdle(d)() {
		t.Fatal("setup: an idle till must be idle")
	}
	return d
}

// A refund has no basket: only the gate that counts changing requests sees it.
func TestUpdateIdle_WaitsForARunningRefundRequest(t *testing.T) {
	d := idleDeps(t)
	leave, ok := d.SwitchGate.Enter(t.Context(), time.Second)
	if !ok {
		t.Fatal("setup: gate closed")
	}
	if autoUpdateIdle(d)() {
		t.Fatal("a changing request (a refund) is running, but the till counts as idle for an update")
	}
	leave()
	if !autoUpdateIdle(d)() {
		t.Fatal("the request is over: idle again")
	}
	if d.SwitchGate.Closed() {
		t.Fatal("asking 'is it idle' left the gate closed")
	}
}

func TestUpdateIdle_WaitsForTheSigningDevice(t *testing.T) {
	d := idleDeps(t)
	fiscalStatusBusy.Lock()
	idle := autoUpdateIdle(d)()
	fiscalStatusBusy.Unlock()
	if idle {
		t.Fatal("the signing device is in use, but the till counts as idle for an update")
	}
}

// The scheduled end of day is no request, so the gate cannot see it.
func TestUpdateIdle_WaitsForARunningEndOfDay(t *testing.T) {
	d := idleDeps(t)
	old := eodClock
	t.Cleanup(func() { eodClock = old })
	asked, idle, blocker := false, true, ""
	eodClock.now = func() time.Time {
		asked, idle, blocker = true, autoUpdateIdle(d)(), tillRestartBlocker(d)
		return time.Now()
	}
	eodClock.waitUntil = func(context.Context, time.Time) error { return nil }
	if _, _, err := generateEOD(t.Context(), d, "system", "", ""); err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Fatal("setup: the end of day did not run")
	}
	if idle || blocker != "eod_running" {
		t.Fatalf("end of day runs: idle=%v blocker=%q, want busy with eod_running", idle, blocker)
	}
	if !autoUpdateIdle(d)() {
		t.Fatal("the end of day is over: idle again")
	}
}

// "Install now" in the status bar restarts the till too.
func TestUpdateApply_RefusedWhileASaleIsOpen(t *testing.T) {
	d := idleDeps(t)
	prepared := false
	mux := updateHarness(t, d, func() {
		updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
			prepared = true
			return func() error { return nil }, nil
		}
	})
	scan(t, d)
	rec := postApply(mux)
	if rec.Code != http.StatusConflict || prepared {
		t.Fatalf("open sale: status=%d prepared=%v (%s)", rec.Code, prepared, rec.Body.String())
	}
}
