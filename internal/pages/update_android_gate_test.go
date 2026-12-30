package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/androidupdate"
)

// The APK downloads for minutes while the till sells: the shell asks again right
// before it replaces the app.
func TestAndroidInstallGate(t *testing.T) {
	h := newPowerHarness(t)
	androidupdate.SetInstallGate(androidInstallGate(h.d))
	t.Cleanup(func() { androidupdate.SetInstallGate(nil); endTillRestart() })
	if !androidupdate.ClaimInstall() || !tillRestarting() {
		t.Fatal("an idle till must allow the install and stop new sales")
	}
	if androidupdate.ClaimInstall() {
		t.Fatal("claimed twice")
	}
	androidupdate.ReleaseInstall()
	if tillRestarting() {
		t.Fatal("a failed install must let the till sell again")
	}
	scan(t, h.d)
	if androidupdate.ClaimInstall() || tillRestarting() {
		t.Fatal("the install went ahead with an open sale")
	}
	androidupdate.SetInstallGate(nil)
	if androidupdate.ClaimInstall() {
		t.Fatal("no till, no answer: must not install")
	}
}
