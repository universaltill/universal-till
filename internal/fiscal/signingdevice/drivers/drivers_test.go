//go:build tsecryptovision && tsesim

package drivers_test

import (
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

type noSettings struct{}

func (noSettings) Get(string) string { return "" }

func TestRegistry_TaggedBuildRegistersBothDrivers(t *testing.T) {
	got := signingdevice.Drivers()
	if len(got) != 2 || got[0] != "cryptovision" || got[1] != "simulator" {
		t.Fatalf("drivers = %v", got)
	}
}

// Test 9: the simulator is refused while the till is live, and with no probe.
func TestSimulatorDriverRefusedWhenLive(t *testing.T) {
	f, _ := signingdevice.Lookup("simulator")
	tse.SetLiveProbe(nil)
	if _, _, err := f(noSettings{}); tse.KindOf(err) != tse.KindSimulatorRefused {
		t.Fatalf("no probe: %v", err)
	}
	t.Cleanup(func() { tse.SetLiveProbe(nil) })
	tse.SetLiveProbe(func() bool { return true })
	if _, _, err := f(noSettings{}); tse.KindOf(err) != tse.KindSimulatorRefused {
		t.Fatalf("live: %v", err)
	}
	tse.SetLiveProbe(func() bool { return false })
	dev, loc, err := f(noSettings{})
	if err != nil || dev == nil || loc == nil {
		t.Fatalf("not live: %v", err)
	}
}
