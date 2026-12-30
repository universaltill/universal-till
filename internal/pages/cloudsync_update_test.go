package pages

import (
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/updates"
)

// "Update now" from my. (ut-docs#8963, ut-docs#2945).

func resetUpdateAsked(t *testing.T) {
	t.Helper()
	drainFollowKick(t)
	updateAsked.Store(false)
	t.Cleanup(func() { updateAsked.Store(false); followForced.set("") })
}

func TestStartUpdate8963_WaitsForTheSaleThenInstallsOnce(t *testing.T) {
	resetUpdateAsked(t)
	dp := newAutoUpdateTestDeps(t)
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false")
	calls := stubAutoUpdateSeams(t, updates.Status{}, updates.Status{Available: true, Latest: "1.5.0"}, true, nil)
	if msg, err := cloudStartUpdate(t.Context(), dp, cloudsync.ShopSetupPayload{"device_id": "d"}); err != nil || msg != "1.5.0" {
		t.Fatalf("%q %v", msg, err)
	}
	if *calls != 0 {
		t.Fatal("installed while the message was applied")
	}
	idle := dp.Engine
	dp.Engine = pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 2000}, nil)
	dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "s", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)
	noon := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	autoUpdateTick(t.Context(), dp, noon)
	if *calls != 0 {
		t.Fatal("installed during a sale")
	}
	dp.Engine = idle
	autoUpdateTick(t.Context(), dp, noon.Add(30*time.Second))
	autoUpdateTick(t.Context(), dp, noon.Add(60*time.Second))
	if *calls != 1 {
		t.Fatalf("installs = %d after the sale, want 1", *calls)
	}
	// The night's own slot is untouched.
	if v, _, _ := dp.Settings.Get(t.Context(), keyAutoUpdateLastAttempt); v != "" {
		t.Errorf("the nightly attempt was spent: %q", v)
	}
}

func TestStartUpdate8963_Refusals(t *testing.T) {
	for want, c := range map[string]struct {
		st        updates.Status
		supported bool
	}{
		updateStartCurrent:     {updates.Status{}, true},
		updateStartNewerData:   {updates.Status{HeldBack: true}, true},
		updateStartUnsupported: {updates.Status{Available: true}, false},
	} {
		resetUpdateAsked(t)
		dp := newAutoUpdateTestDeps(t)
		stubAutoUpdateSeams(t, updates.Status{}, c.st, c.supported, nil)
		var re *cloudsync.ReasonError
		if _, err := cloudStartUpdate(t.Context(), dp, nil); !errors.As(err, &re) || re.Key != want {
			t.Errorf("%v, want %s", err, want)
		}
		if updateAsked.Load() {
			t.Errorf("%s: an update is pending after a refusal", want)
		}
	}
}

func TestStartUpdate8963_ExtraTillTakesTheMainTillsVersion(t *testing.T) {
	resetUpdateAsked(t)
	dp := newFollowReplicaDeps(t, "1.4.0")
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false")
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	if msg, err := cloudStartUpdate(t.Context(), dp, nil); err != nil || msg != "1.4.0" {
		t.Fatalf("%q %v", msg, err)
	}
	autoUpdateTick(t.Context(), dp, tickNow)
	if len(*applied) != 1 || (*applied)[0] != "1.4.0" {
		t.Fatalf("applied %v", *applied)
	}
}
