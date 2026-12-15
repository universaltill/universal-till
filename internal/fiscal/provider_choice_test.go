package fiscal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

type mapSettings map[string]string

func (m mapSettings) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := m[k]
	return v, ok, nil
}

func TestActiveProvider_DefaultsToNone(t *testing.T) {
	for name, s := range map[string]mapSettings{
		"unset": {}, "blank": {"fiscal.signing_provider.de": "  "}, "garbage": {"fiscal.signing_provider.de": "rm -rf"},
	} {
		if got, _ := ActiveProvider(context.Background(), s, "DE"); got != ProviderNone {
			t.Errorf("%s: %q, want none", name, got)
		}
	}
	got, _ := ActiveProvider(context.Background(), mapSettings{"fiscal.signing_provider.de": "hardware_tse"}, "DE")
	if got != ProviderHardware {
		t.Fatalf("got %q", got)
	}
}

// Test 35: hardware_tse is unselectable with an empty registry; the deferred
// providers never are.
func TestSelectable(t *testing.T) {
	if !Selectable(ProviderNone, nil) {
		t.Error("none is always selectable")
	}
	if Selectable(ProviderHardware, nil) {
		t.Error("hardware_tse with an empty registry must not be selectable")
	}
	if !Selectable(ProviderHardware, []string{"simulator"}) {
		t.Error("hardware_tse with a driver is selectable")
	}
	for _, p := range []string{ProviderFiskalyManaged, ProviderFiskaltrust, "x"} {
		if Selectable(p, []string{"cryptovision"}) {
			t.Errorf("%s must not be selectable in this phase", p)
		}
	}
}

func TestDeviceCredential_RoundTripAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fiscal", "signing_device_credential.json")
	st := NewSigningDeviceCredentialStoreAt(path)
	if _, ok, _ := LoadDeviceCredential(st); ok {
		t.Fatal("nothing stored yet")
	}
	if err := SaveDeviceCredential(st, DeviceCredential{Serial: "ab12", TimeAdminPIN: tse.SecretFromString("87654321")}); err != nil {
		t.Fatal(err)
	}
	c, ok, err := LoadDeviceCredential(st)
	if err != nil || !ok || c.Serial != "ab12" || string(c.TimeAdminPIN.Reveal()) != "87654321" {
		t.Fatalf("round trip: %+v %v %v", c, ok, err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", fi.Mode().Perm())
	}
	if err := SaveDeviceCredential(st, DeviceCredential{}); err == nil {
		t.Fatal("an empty PIN must be refused")
	}
	// A fiskaly credential in the same file is not a hardware credential.
	_ = st.Save(map[string]any{"api_key": "k"})
	if _, ok, _ := LoadDeviceCredential(st); ok {
		t.Fatal("foreign credential read as hardware")
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "puk") {
		t.Fatal("no PUK field may exist in the credential file")
	}
}

func TestSelectableCloud(t *testing.T) {
	cases := []struct {
		name     string
		provider string
		flag, ok bool
		want     bool
	}{
		{"flag on and subscriber", ProviderFiskaltrust, true, true, true},
		{"no subscriber", ProviderFiskaltrust, true, false, false},
		{"flag off", ProviderFiskaltrust, false, true, false},
		{"another provider", ProviderFiskalyManaged, true, true, false},
		{"hardware is not a cloud account", ProviderHardware, true, true, false},
	}
	for _, c := range cases {
		if got := SelectableCloud(c.provider, c.flag, c.ok); got != c.want {
			t.Errorf("%s: SelectableCloud = %v, want %v", c.name, got, c.want)
		}
	}
	// The plain Selectable still never offers it (the build-time seam is separate).
	if Selectable(ProviderFiskaltrust, []string{"x"}) {
		t.Error("Selectable must stay false for the cloud provider")
	}
	if got := SigningProviderEnvKey(" DE "); got != "fiscal.signing_provider_env.de" {
		t.Errorf("env key %q", got)
	}
	if got := SigningProviderStatusKey("DE"); got != "fiscal.signing_provider_status.de" {
		t.Errorf("status key %q", got)
	}
}
