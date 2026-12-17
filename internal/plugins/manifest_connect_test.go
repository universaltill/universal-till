package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The connect block is opaque to core and signed as the LAST manifest field
// (after link_hosts); migrate_settings sits between test_only and link_hosts.
// ut-cloud's signing.CanonicalManifest mirrors this order.

func signedConnectManifest() *Manifest {
	m := legacyManifest("com.example.demosig", "", legacyDemoKey)
	m.LinkHosts = []string{"example.com"}
	m.MigrateSettings = []ManifestSettingMigration{{From: "payments.demo.mode", To: "credential_source", Once: true}}
	m.Connect = json.RawMessage(`{"provider":"demo","flow":"oauth_code","x":[1,2]}`)
	m.CanonicalType, m.DeviceArch = "payment", "any"
	return m
}

func TestManifestConnect_CanonicalOrderAndSignature(t *testing.T) {
	m := signedConnectManifest()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	i, j, k := strings.Index(s, `"migrate_settings"`), strings.Index(s, `"link_hosts"`), strings.Index(s, `"connect"`)
	if !(0 < i && i < j && j < k) || !strings.HasSuffix(s, `"connect":{"provider":"demo","flow":"oauth_code","x":[1,2]}}`) {
		t.Fatalf("canonical order wrong: %s", s)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	files := []testPkgFile{{name: "plugin-bin", data: []byte("b"), mode: 0o755}}
	signTestManifest(t, m, priv, files)
	mv, err := NewManifestVerifier(hex.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	verify := func(m *Manifest) *VerificationResult {
		dir := t.TempDir()
		b, _ := json.Marshal(m)
		_ = os.WriteFile(filepath.Join(dir, "plugin-bin"), []byte("b"), 0o755)
		p := filepath.Join(dir, "manifest.json")
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		res, _ := mv.VerifyManifest(p)
		if res == nil {
			return &VerificationResult{}
		}
		return res
	}
	if res := verify(m); !res.SignatureVerified {
		t.Fatalf("a signed manifest with connect, legacy_key and migrate_settings must verify: %v", res.Errors)
	}
	for name, tamper := range map[string]func(*Manifest){
		"connect":          func(x *Manifest) { x.Connect = json.RawMessage(`{"provider":"evil"}`) },
		"link_hosts":       func(x *Manifest) { x.LinkHosts = []string{"evil.com"} },
		"migrate_settings": func(x *Manifest) { x.MigrateSettings[0].From = "payments.other.mode" },
		"legacy_key":       func(x *Manifest) { x.Settings[0].LegacyKey = "payments.other.credential_source" },
	} {
		c := *signedConnectManifest()
		c.Signature, c.ContentDigest, c.ContentSignature = m.Signature, m.ContentDigest, m.ContentSignature
		tamper(&c)
		if res := verify(&c); res.SignatureVerified {
			t.Errorf("a tampered %s must fail verification", name)
		}
	}
}

func TestManifestConnect_SizeAndShape(t *testing.T) {
	m := signedConnectManifest()
	if err := validateConnect(m); err != nil {
		t.Fatal(err)
	}
	m.Connect = json.RawMessage(`[1]`)
	if validateConnect(m) == nil {
		t.Error("connect must be an object")
	}
	m.Connect = json.RawMessage(`{"a":"` + strings.Repeat("x", MaxConnectBytes) + `"}`)
	if validateConnect(m) == nil {
		t.Error("an oversized connect block must be refused")
	}
}
