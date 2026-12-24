package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

func TestRefuseOnOlderTill(t *testing.T) {
	for _, c := range []struct {
		min, till string
		refused   bool
	}{
		{"0.45.1", "0.45.0", true},
		{"0.45.1", "v0.45.0", true},
		{"0.100.0", "0.45.0", true},
		{"0.45.0", "0.45.0", false},
		{"0.9.0", "0.45.0", false},
		{"", "0.45.0", false},
		{"1.0.0", "0.45.0", false}, // the placeholder nine published plugins carry
		{"1.0.1", "0.45.0", true},
		{"2.5.0", "0.45.0", true},
		// A build that is not a plain release can be ahead of every release.
		// The placeholder written another way is still the placeholder.
		{"1.0", "0.45.0", false}, {"v1.0.0", "0.45.0", false}, {" 1.0.0", "0.45.0", false}, {"1", "0.45.0", false},
		{"0.46", "0.45.0", true}, {"v0.45.1", "0.45.0", true},
		{"0.45.1", "dev", false}, {"0.45.1", "", false}, {"0.45.1", "0.0.0-6955", false}, {"0.45.1", "0.45.1-rc1", false},
	} {
		err := refuseOnOlderTill(&Manifest{MinPOSVersion: c.min}, c.till)
		if errors.Is(err, ErrTillTooOld) != c.refused || (err != nil) != c.refused {
			t.Errorf("min %q on till %q: %v, want refused %v", c.min, c.till, err, c.refused)
		}
	}
}

// A refused update leaves the installed version and says what to do.
func TestMarketplaceInstall_UpdateForANewerTillKeepsTheInstalledVersion(t *testing.T) {
	was := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = was })
	buildinfo.Version = "0.45.0"
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	db := openMarketplaceInstallerDB(t)
	defer db.Close()
	perms := []string{"view:sales"}
	if err := tryInstallAIManifestMin(t, db, publicKey, privateKey, "1.0.0", "0.45.0", perms); err != nil {
		t.Fatalf("a version this till can run: %v", err)
	}
	err = tryInstallAIManifestMin(t, db, publicKey, privateKey, "1.0.1", "0.45.1", perms)
	if !errors.Is(err, ErrTillTooOld) {
		t.Fatalf("update for a newer till: err = %v, want ErrTillTooOld", err)
	}
	if f := ClassifyInstallError(err, true); f.MessageKey != "plugins.install.error.till_too_old" || f.Retryable {
		t.Errorf("message = %+v", f)
	}
	var version string
	var active bool
	if err := db.QueryRow(`SELECT version, is_active FROM plugins WHERE id = 'com.test.aiagent'`).Scan(&version, &active); err != nil || version != "1.0.0" || !active {
		t.Errorf("installed = %s active %v (%v), want 1.0.0 still on", version, active, err)
	}
}

func TestImport_RefusesAPluginForANewerTill(t *testing.T) {
	was := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = was })
	buildinfo.Version = "0.45.0"
	imp, base := newTestImporter(t)
	var m map[string]any
	if err := json.Unmarshal(validImportManifest("com.test.newer"), &m); err != nil {
		t.Fatal(err)
	}
	m["min_pos_version"] = "0.45.1"
	raw, _ := json.Marshal(m)
	archive := filepath.Join(t.TempDir(), "plugin.zip")
	writeZipArchive(t, archive, map[string][]byte{"manifest.json": raw, "assets/a.txt": []byte("hello")})
	_, err := imp.Import(t.Context(), &ImportRequest{FilePath: archive, TrustLevel: "untrusted", Uploader: "tester", SkipSignature: true})
	if !errors.Is(err, ErrTillTooOld) {
		t.Fatalf("err = %v, want ErrTillTooOld", err)
	}
	if _, err := os.Stat(filepath.Join(base, "com.test.newer")); !os.IsNotExist(err) {
		t.Errorf("files were left behind: %v", err)
	}
}

// A minimum that is not a version is refused, whatever the till.
func TestRefuseOnOlderTill_NotAVersion(t *testing.T) {
	for _, min := range []string{"abc", "1.x", "1.0.0.0", "-1.0", "1..0", "0.45.1-rc1"} {
		if err := refuseOnOlderTill(&Manifest{MinPOSVersion: min}, "0.45.0"); !errors.Is(err, ErrBadMinTill) {
			t.Errorf("min %q: %v, want ErrBadMinTill", min, err)
		}
	}
}

// The signature is checked before the version: an unsigned or wrongly signed
// file is refused as such, never as "needs a newer till".
func TestImport_SignatureBeforeMinVersion(t *testing.T) {
	was := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = was })
	buildinfo.Version = "0.45.0"
	imp, _ := newTestImporter(t)
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	v, err := NewManifestVerifier(hex.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	imp.verifier = v
	var m map[string]any
	if err := json.Unmarshal(validImportManifest("com.test.unsigned"), &m); err != nil {
		t.Fatal(err)
	}
	m["min_pos_version"] = "0.45.1"
	raw, _ := json.Marshal(m)
	archive := filepath.Join(t.TempDir(), "plugin.zip")
	writeZipArchive(t, archive, map[string][]byte{"manifest.json": raw, "assets/a.txt": []byte("hello")})
	_, err = imp.Import(t.Context(), &ImportRequest{FilePath: archive, TrustLevel: "untrusted", Uploader: "tester"})
	if err == nil || errors.Is(err, ErrTillTooOld) {
		t.Fatalf("err = %v, want the signature refusal", err)
	}
}
