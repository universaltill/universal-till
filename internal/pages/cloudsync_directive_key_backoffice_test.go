package pages

import (
	"os"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#7970 slice 2: a back-office replica reports role=backoffice, a
// main-till role. It reports (and creates) its directive key once it holds a
// valid sync.till_role, which its check-in sends as till_role so ut-cloud
// keeps it out of main-till seal targets (claims.SealExcluded rule (b)).
// Without one (joined an older main till, no admin pull yet) it reports and
// creates no key, so the cloud can't seal main-till directives to it.
func TestDeviceExtra_DirectiveKey_BackofficeReplica(t *testing.T) {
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

	// No sync.till_role yet, then an invalid one: no key, no key file.
	for _, role := range []string{"", "bogus"} {
		if err := dp.Settings.Set(t.Context(), tillRoleSettingsKey, role); err != nil {
			t.Fatal(err)
		}
		if _, ok := hooks.DeviceExtra(t.Context())["directive_key"]; ok {
			t.Fatalf("till_role %q: a back-office replica the cloud can't recognise reported a directive_key", role)
		}
		if _, err := os.Stat(keyFile); err == nil {
			t.Fatalf("till_role %q: a back-office replica the cloud can't recognise created a directive key", role)
		}
	}

	// The first admin pull records the role: the key is reported.
	if err := dp.Settings.Set(t.Context(), tillRoleSettingsKey, "additional"); err != nil {
		t.Fatal(err)
	}
	rep, ok := hooks.DeviceExtra(t.Context())["directive_key"]
	if !ok || rep == nil {
		t.Fatal("a back-office replica with till_role additional reports no directive_key")
	}
	if _, err := os.Stat(keyFile); err != nil {
		t.Fatalf("a back-office replica with a till_role created no directive key: %v", err)
	}

	// A register-mode replica reports even without a till_role (its role
	// is not a main-till role), and the key never rotates.
	for _, set := range [][2]string{{"display.mode", "register"}, {tillRoleSettingsKey, ""}} {
		if err := dp.Settings.Set(t.Context(), set[0], set[1]); err != nil {
			t.Fatal(err)
		}
	}
	again, ok := hooks.DeviceExtra(t.Context())["directive_key"]
	if !ok {
		t.Fatal("a register replica reports no directive_key")
	}
	if !reflect.DeepEqual(rep, again) {
		t.Fatalf("directive_key changed: %v -> %v", rep, again)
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
