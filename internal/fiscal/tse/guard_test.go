//go:build tsecryptovision || tsesim

package tse

import "testing"

func notLive() bool { return false }

func TestRefuseSimulator(t *testing.T) {
	if err := RefuseSimulator(func() bool { return true }); KindOf(err) != KindSimulatorRefused {
		t.Fatalf("live mode must refuse, got %v", err)
	}
	err := RefuseSimulator(notLive)
	if ReleaseBuild && KindOf(err) != KindSimulatorRefused {
		t.Fatalf("release build must refuse, got %v", err)
	}
	if !ReleaseBuild && err != nil {
		t.Fatalf("dev build, not live: allowed, got %v", err)
	}
}

// I5: the live check is required; a missing check is a refusal, never "not live".
func TestRefuseSimulator_NilCheckFailsClosed(t *testing.T) {
	if err := RefuseSimulator(nil); KindOf(err) != KindSimulatorRefused {
		t.Fatalf("nil live check must refuse, got %v", err)
	}
}

// I5: the till's own probe refuses even when the caller says "not live".
func TestRefuseSimulator_TillProbeOverridesTheCaller(t *testing.T) {
	SetLiveProbe(func() bool { return true })
	t.Cleanup(func() { SetLiveProbe(nil) })
	if err := RefuseSimulator(notLive); KindOf(err) != KindSimulatorRefused {
		t.Fatalf("a live till must refuse the simulator whatever the caller passes, got %v", err)
	}
}
