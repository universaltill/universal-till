package pages

import (
	"os"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#7436 slice 2 (review H1): a back-office replica reports no
// directive key (and creates none), a back-office main till still does.
func TestDeviceExtra_DirectiveKey_BackofficeReplicaOmitted(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	orig := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(orig) })
	keyFile := paths.Data("secrets", "directive-x25519.key")
	if err := dp.Settings.Set(t.Context(), "display.mode", "backoffice"); err != nil {
		t.Fatal(err)
	}
	setReplica(t, dp)
	hooks := buildCloudHooks(dp, nil)
	if _, ok := hooks.DeviceExtra(t.Context())["directive_key"]; ok {
		t.Fatal("a back-office replica reported a directive_key")
	}
	if _, err := os.Stat(keyFile); err == nil {
		t.Fatal("a back-office replica created a directive key")
	}

	// A register-mode replica still reports.
	if err := dp.Settings.Set(t.Context(), "display.mode", "register"); err != nil {
		t.Fatal(err)
	}
	if _, ok := hooks.DeviceExtra(t.Context())["directive_key"]; !ok {
		t.Fatal("a register replica reports no directive_key")
	}
}

func TestDeviceExtra_DirectiveKey_BackofficeMainReports(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	orig := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(orig) })
	if err := dp.Settings.Set(t.Context(), "display.mode", "backoffice"); err != nil {
		t.Fatal(err)
	}
	if _, ok := buildCloudHooks(dp, nil).DeviceExtra(t.Context())["directive_key"]; !ok {
		t.Fatal("a back-office main till reports no directive_key")
	}
}
