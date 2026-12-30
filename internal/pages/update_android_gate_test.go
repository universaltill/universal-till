package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/androidupdate/installgate"
)

// The APK downloads for minutes while the till sells: the shell asks again right
// before it replaces the app.
func TestAndroidInstallGate(t *testing.T) {
	h := newPowerHarness(t)
	installgate.Current.Store(androidInstallGate(h.d))
	t.Cleanup(func() { installgate.Current.Store(nil); endTillRestart() })
	if !installgate.Current.Load().Claim() || !tillRestarting() {
		t.Fatal("an idle till must allow the install and stop new sales")
	}
	if installgate.Current.Load().Claim() {
		t.Fatal("claimed twice")
	}
	installgate.Current.Load().Release()
	if tillRestarting() {
		t.Fatal("a failed install must let the till sell again")
	}
	scan(t, h.d)
	if installgate.Current.Load().Claim() || tillRestarting() {
		t.Fatal("the install went ahead with an open sale")
	}
}
