package pages

import (
	"os"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#7970 slice 2: a back-office replica reports its directive key
// (and creates it) like every other till. ut-cloud keeps a replica-joined
// device out of main-till seal-target selection (claims.SealExcluded), so
// the interim that hid this key (ut-docs#7436 slice 2, review H1) is gone.
func TestDeviceExtra_DirectiveKey_BackofficeReplicaReports(t *testing.T) {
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
	rep, ok := hooks.DeviceExtra(t.Context())["directive_key"]
	if !ok || rep == nil {
		t.Fatal("a back-office replica reports no directive_key")
	}
	if _, err := os.Stat(keyFile); err != nil {
		t.Fatalf("a back-office replica created no directive key: %v", err)
	}

	// Switching to register mode keeps the same key (no rotation).
	if err := dp.Settings.Set(t.Context(), "display.mode", "register"); err != nil {
		t.Fatal(err)
	}
	again, ok := hooks.DeviceExtra(t.Context())["directive_key"]
	if !ok {
		t.Fatal("a register replica reports no directive_key")
	}
	if !reflect.DeepEqual(rep, again) {
		t.Fatalf("directive_key changed with display.mode: %v -> %v", rep, again)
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
