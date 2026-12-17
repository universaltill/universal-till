package pages

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0266 E266-3 (Fable review 2026-12-16), merge blocker: the debug-only
// skip_signature input must be gone from the shipped UI, and a build without
// -tags devplugins must refuse an unsigned bundle even when the request asks
// to skip the signature. The dev-only path (a devplugins build, used by the
// local hand test's plugin.sh) is not tested here.

func TestSkipSignature_NotInAnyShippedTemplateOrScript(t *testing.T) {
	var hits []string
	for _, root := range []string{"web/ui", "web/public"} {
		err := filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return err
			}
			if !strings.HasSuffix(p, ".html") && !strings.HasSuffix(p, ".js") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), "skip_signature") {
				hits = append(hits, p)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if len(hits) > 0 {
		t.Fatalf("skip_signature is sent by shipped UI files (merge blocker, ADR-0266 E266-3): %v", hits)
	}
}

func TestImportFromFile_SkipSignatureRefusedOutsideDevplugins(t *testing.T) {
	if plugins.UnsignedPluginsAllowed() {
		t.Skip("a -tags devplugins build honours skip_signature by design (local hand test only)")
	}
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	setCompiledMarketplaceKey(t, "")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = hex.EncodeToString(pub)
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	m := plugins.Manifest{ID: "com.test.skipsig", Name: "Skip", Version: "1.0.0", Entrypoint: "./plugin",
		Runtime: "go", CanonicalType: "page", DeviceArch: "any"} // unsigned
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, writePluginBundle(t, m), "skipsig.tar.gz", map[string]string{"skip_signature": "true"}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("an unsigned bundle with skip_signature=true was not refused: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.skipsig"]; ok {
		t.Fatal("an unsigned bundle was installed in a release build")
	}
}
