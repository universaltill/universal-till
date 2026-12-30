package mobile

import (
	"testing"

	"github.com/universaltill/universal-till/internal/androidupdate/installgate"
)

func TestUpdateInstallNeedsTheTill(t *testing.T) {
	installgate.Current.Store(nil)
	t.Cleanup(func() { installgate.Current.Store(nil) })
	ReleaseUpdateInstall() // nothing to release: no panic
	if ClaimUpdateInstall() || NewestUpdateVersion() != "" {
		t.Fatal("no till, no answer: must not install")
	}
	released := false
	installgate.Current.Store(&installgate.Gate{
		Claim: func() bool { return true }, Release: func() { released = true }, Newest: func() string { return "1.2.3" },
	})
	ReleaseUpdateInstall()
	if !ClaimUpdateInstall() || NewestUpdateVersion() != "1.2.3" || !released {
		t.Fatal("the shell must get the till's answers")
	}
}
