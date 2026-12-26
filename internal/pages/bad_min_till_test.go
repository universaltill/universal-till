package pages

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// A version whose min_pos_version is not a version never becomes valid, so a
// joined till does not download it again on every tick (review of #3172).
func TestConvergePluginSet_BadMinTillIsNotDownloadedAgain(t *testing.T) {
	t.Cleanup(resetTillTooOldRefusals)
	dp := newMigratedSyncDeps(t, "bad-min-till.db")
	stubRecompute(t)
	orig := pluginSyncInstall
	t.Cleanup(func() { pluginSyncInstall = orig })
	var asked []string
	pluginSyncInstall = func(_ context.Context, _ *common.Deps, listing, version string, _ bool, _ []string) (string, error) {
		asked = append(asked, listing+"@"+version)
		return "", fmt.Errorf("install: %w: has \"latest\"", plugins.ErrBadMinTill)
	}
	for i := 0; i < 3; i++ {
		convergePluginSet(t.Context(), dp, []data.PluginSyncRow{followRow})
	}
	if len(asked) != 1 {
		t.Fatalf("downloads = %v, want one", asked)
	}
}

// Import from file: the operator is told the minimum till version is not a
// version, and which value the file carries.
func TestHandleImportFromFile_BadMinTillNamesTheValue(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := plugins.Manifest{ID: "com.test.badmin", Name: "B", Version: "1.0.0", Entrypoint: "./plugin",
		Runtime: "go", CanonicalType: "page", DeviceArch: "any", MinPOSVersion: "latest"}
	signPluginManifest(t, &m, priv, nil)
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = hex.EncodeToString(pub)
	deps := newPluginAPIDeps(t, openRealSchemaPagesDB(t), cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, writePluginBundle(t, m), "badmin.tar.gz", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, `"latest"`) || !strings.Contains(body, "not a version number") {
		t.Fatalf("body = %q, want the bad value named", body)
	}
	if _, ok := deps.Pm.Installed["com.test.badmin"]; ok {
		t.Fatal("installed")
	}
}
