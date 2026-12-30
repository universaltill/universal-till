package pages

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate/apkprefetch"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/updates"
)

func nightTestSetup(t *testing.T, current, fresh updates.Status, bridge *fakePrefetcher) (*common.Deps, time.Time) {
	t.Helper()
	d := dueAndroidDeps(t)
	when := windowAt(0, 10, 0)
	prevGOOS, prevBuild, prevCurrent, prevFresh, prevBridge, prevJitter := autoUpdateGOOS, autoUpdateBuildVersion, autoUpdateCurrent, autoUpdateCheckNow, autoUpdatePrefetcher, autoUpdateJitter
	autoUpdateGOOS = "android"
	autoUpdateBuildVersion = func() string { return "1.0.0" }
	autoUpdateCurrent = func() updates.Status { return current }
	autoUpdateCheckNow = func(context.Context) updates.Status { return fresh }
	autoUpdatePrefetcher = func() apkprefetch.Prefetcher {
		if bridge == nil {
			return nil
		}
		return bridge
	}
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return 0 }
	t.Cleanup(func() {
		autoUpdateGOOS, autoUpdateBuildVersion, autoUpdateCurrent, autoUpdateCheckNow, autoUpdatePrefetcher, autoUpdateJitter = prevGOOS, prevBuild, prevCurrent, prevFresh, prevBridge, prevJitter
	})
	t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelSideload))
	t.Cleanup(endTillRestart)
	return d, when
}

func TestAndroidNightInstallTick_GatesLeaveSlotFree(t *testing.T) {
	available := updates.Status{Available: true, Latest: "1.1.0"}
	cases := []struct {
		name           string
		prepare        func(*testing.T, *common.Deps)
		current, fresh updates.Status
		bridge         *fakePrefetcher
	}{
		{"not due", func(t *testing.T, d *common.Deps) {}, available, available, &fakePrefetcher{prepared: true}},
		{"dev build", func(t *testing.T, d *common.Deps) { autoUpdateBuildVersion = func() string { return "dev" } }, available, available, &fakePrefetcher{prepared: true}},
		{"cached unavailable", func(t *testing.T, d *common.Deps) {}, updates.Status{}, available, &fakePrefetcher{prepared: true}},
		{"store channel", func(t *testing.T, d *common.Deps) { t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelPlay)) }, available, available, &fakePrefetcher{prepared: true}},
		{"no bridge", func(t *testing.T, d *common.Deps) {}, available, available, nil},
		{"restart blocker", func(t *testing.T, d *common.Deps) {
			d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku", Name: "Tea", Qty: 1, PriceCents: 100}, 1, nil)
		}, available, available, &fakePrefetcher{prepared: true}},
		{"not prepared", func(t *testing.T, d *common.Deps) {}, available, available, &fakePrefetcher{}},
		{"fresh unavailable", func(t *testing.T, d *common.Deps) {}, available, updates.Status{}, &fakePrefetcher{prepared: true}},
		{"idle gate closed", func(t *testing.T, d *common.Deps) {
			d.SwitchGate = newSwitchGate()
			leave, _ := d.SwitchGate.Enter(t.Context(), time.Second)
			t.Cleanup(leave)
		}, available, available, &fakePrefetcher{prepared: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, when := nightTestSetup(t, tc.current, tc.fresh, tc.bridge)
			tc.prepare(t, d)
			if tc.name == "not due" {
				when = when.Add(-time.Hour)
			}
			androidNightInstallTick(t.Context(), d, when, true, tickHHMM, 0, "")
			if tc.bridge != nil && tc.bridge.commitCalls != 0 {
				t.Fatalf("commits=%d, want 0", tc.bridge.commitCalls)
			}
			if slotOf(t, d) != "" {
				t.Fatalf("slot spent early: %q", slotOf(t, d))
			}
		})
	}
}

func TestAndroidNightInstallTick_CommitsOncePerSlot(t *testing.T) {
	d, when := nightTestSetup(t, updates.Status{Available: true}, updates.Status{Available: true}, &fakePrefetcher{prepared: true})
	bridge := autoUpdatePrefetcher().(*fakePrefetcher)
	for i := 0; i < 3; i++ {
		androidNightInstallTick(t.Context(), d, when.Add(time.Duration(i)*time.Second), true, tickHHMM, 0, slotOf(t, d))
	}
	if bridge.commitCalls != 1 {
		t.Fatalf("commits=%d, want exactly 1", bridge.commitCalls)
	}
	if !tillRestarting() {
		t.Fatal("a sale can start while Android installs")
	}
	if got := slotOf(t, d); got != when.Format("2006-01-02") {
		t.Fatalf("slot=%q", got)
	}
}

func TestAndroidNightInstallTick_OpenSaleLeavesSlotFree(t *testing.T) {
	bridge := &fakePrefetcher{prepared: true}
	d, when := nightTestSetup(t, updates.Status{Available: true}, updates.Status{Available: true}, bridge)
	d.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku", Name: "Tea", Qty: 1, PriceCents: 100}, 1, nil)
	androidNightInstallTick(t.Context(), d, when, true, tickHHMM, 0, "")
	if bridge.commitCalls != 0 || slotOf(t, d) != "" {
		t.Fatalf("commits=%d slot=%q, want no commit and free slot", bridge.commitCalls, slotOf(t, d))
	}
}

func TestAndroidNightInstallTick_PrepareThenCommitAndCommitErrorUsesSlot(t *testing.T) {
	bridge := &fakePrefetcher{commitErr: errors.New("commit failed")}
	d, when := nightTestSetup(t, updates.Status{Available: true}, updates.Status{Available: true}, bridge)
	androidNightInstallTick(t.Context(), d, when, true, tickHHMM, 0, "")
	if bridge.commitCalls != 0 || slotOf(t, d) != "" {
		t.Fatal("unprepared tick should leave slot free")
	}
	bridge.prepared = true
	androidNightInstallTick(t.Context(), d, when.Add(time.Second), true, tickHHMM, 0, "")
	androidNightInstallTick(t.Context(), d, when.Add(2*time.Second), true, tickHHMM, 0, slotOf(t, d))
	if bridge.commitCalls != 1 {
		t.Fatalf("commit calls=%d, want 1 after error", bridge.commitCalls)
	}
	if tillRestarting() {
		t.Fatal("a failed install must let the till sell again")
	}
}

func TestAndroidNightInstallTick_FreshNewerReleaseLeavesSlotFree(t *testing.T) {
	current := updates.Status{Available: true, Latest: "0.49.0"}
	fresh := updates.Status{Available: true, Latest: "0.50.0"}
	bridge := &fakePrefetcher{prepared: true}
	d, when := nightTestSetup(t, current, fresh, bridge)
	autoUpdateCurrent = func() updates.Status { return current }
	androidNightInstallTick(t.Context(), d, when, true, tickHHMM, 0, "")
	if bridge.commitCalls != 0 || slotOf(t, d) != "" {
		t.Fatalf("after fresh newer release: commits=%d slot=%q, want no commit and free slot", bridge.commitCalls, slotOf(t, d))
	}
	if len(bridge.prepareVersions) != 1 || bridge.prepareVersions[0] != "0.49.0" {
		t.Fatalf("prepare versions=%v, want initial latest 0.49.0", bridge.prepareVersions)
	}

	current = fresh
	bridge.prepared = true
	androidNightInstallTick(t.Context(), d, when.Add(time.Second), true, tickHHMM, 0, "")
	if bridge.commitCalls != 1 || slotOf(t, d) != when.Format("2006-01-02") {
		t.Fatalf("next tick: commits=%d slot=%q, want commit and spent slot", bridge.commitCalls, slotOf(t, d))
	}
	if len(bridge.prepareVersions) != 2 || bridge.prepareVersions[1] != "0.50.0" {
		t.Fatalf("prepare versions=%v, want next latest 0.50.0", bridge.prepareVersions)
	}
}

func TestAndroidNightInstallTick_SlotWriteFailureSkipsCommit(t *testing.T) {
	bridge := &fakePrefetcher{prepared: true}
	d, when := nightTestSetup(t, updates.Status{Available: true}, updates.Status{Available: true}, bridge)
	if _, err := d.Db.Exec(`CREATE TRIGGER fail_night_attempt BEFORE INSERT ON settings WHEN NEW.key = 'update.auto_last_attempt' BEGIN SELECT RAISE(FAIL, 'write denied'); END`); err != nil {
		t.Fatal(err)
	}
	androidNightInstallTick(t.Context(), d, when, true, tickHHMM, 0, "")
	if bridge.commitCalls != 0 {
		t.Fatalf("commit calls=%d after failed slot write, want 0", bridge.commitCalls)
	}
}
