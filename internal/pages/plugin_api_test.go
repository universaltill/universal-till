package pages

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/settings"
)

// --- shared helpers for the plugin lifecycle handlers ---------------------

// openRealSchemaPagesDB builds a DB with the real migrated schema. The lifecycle
// write paths (SetPluginActive, PersistManifest, DeletePlugin) touch columns the
// simplified seedForPages fixture doesn't have (e.g. plugins.installed_from_url,
// installed_sha256), so they need the production schema to exercise the
// success branches rather than only the DB-error branch.
func openRealSchemaPagesDB(t *testing.T) *sql.DB {
	t.Helper()
	database := openPagesTestDB(t)
	t.Cleanup(func() { database.Close() })
	return database
}

// isolatePluginsDir points paths.Plugins() at a throwaway directory so import /
// export / uninstall file operations never touch the repo's ./data tree.
func isolatePluginsDir(t *testing.T) {
	t.Helper()
	orig := paths.DataDir()
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init(orig) })
}

func basePluginCfg() *config.Config {
	return &config.Config{
		Theme:   "default",
		Locales: config.Locales{Currency: "GBP", Locale: "en", TaxRateBP: 2000},
	}
}

func newPluginAPIDeps(t *testing.T, db *sql.DB, cfg *config.Config) *common.Deps {
	t.Helper()
	if cfg == nil {
		cfg = basePluginCfg()
	}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	d := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		Pm:       pm,
		Settings: settings.NewStore(db),
		Menu:     []common.MenuItem{{Href: "/plugins", Label: "Plugins"}},
	}
	// ut-docs#8012: a config naming a store other than config's default
	// store-NAME fallback stands for a registered till; enroll must agree.
	if id := cfg.Marketplace.StoreID; id != "" && id != config.DefaultStoreName {
		pinStoreIdentity(t, d)
	}
	return d
}

// pinStoreIdentity makes enroll see a real (env-pinned) store identity, as a
// registered till has, and resets enroll afterwards (after the env var is
// restored: cleanups run last-in first-out).
func pinStoreIdentity(t *testing.T, d *common.Deps) {
	t.Helper()
	t.Cleanup(func() { enroll.Init(context.Background(), &config.Config{}, newMemKV(), &sync.WaitGroup{}) })
	t.Setenv("UT_MARKETPLACE_STORE_ID", "store-8012")
	enroll.Init(t.Context(), &config.Config{}, d.Settings, &sync.WaitGroup{})
}

// seedInstalledPlugin installs a minimal plugin through the real persistence
// path so it shows up in Pm.Installed after a reload.
func seedInstalledPlugin(t *testing.T, db *sql.DB, id, version string) {
	t.Helper()
	m := &plugins.Manifest{
		ID:            id,
		Name:          id,
		Version:       version,
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
	}
	if err := plugins.PersistManifest(t.Context(), db, m, plugins.InstallOptions{
		TrustLevel: "untrusted",
		Uploader:   "test",
	}); err != nil {
		t.Fatalf("seed installed plugin %s: %v", id, err)
	}
}

// writePluginBundle serialises m into a manifest.json at the root of a fresh
// .tar.gz — the exact layout Importer.Import expects.
func writePluginBundle(t *testing.T, m plugins.Manifest) string {
	t.Helper()
	bundlePath := filepath.Join(t.TempDir(), "bundle.tar.gz")
	f, err := os.Create(bundlePath)
	if err != nil {
		t.Fatalf("create bundle: %v", err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	manifestBytes, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:     "manifest.json",
		Mode:     0o644,
		Size:     int64(len(manifestBytes)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(manifestBytes); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return bundlePath
}

// importRequest builds the multipart POST the import-from-file handler expects.
func importRequest(t *testing.T, bundlePath, filename string, fields map[string]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("plugin_file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	src, err := os.Open(bundlePath)
	if err != nil {
		t.Fatalf("open bundle: %v", err)
	}
	if _, err := io.Copy(fw, src); err != nil {
		src.Close()
		t.Fatalf("copy bundle: %v", err)
	}
	src.Close()
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/import-from-file", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

// signedManifest returns a manifest carrying a valid Ed25519 signature over its
// own canonical form (signature field cleared), plus the hex public key that
// verifies it — mirroring exactly how ManifestVerifier recomputes the canonical
// bytes.
func signedManifest(t *testing.T, id, version string) (plugins.Manifest, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	m := plugins.Manifest{
		ID:            id,
		Name:          id,
		Version:       version,
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
	}
	signPluginManifest(t, &m, priv, nil) // writePluginBundle packs manifest.json only
	return m, hex.EncodeToString(pub)
}

// --- setPluginActiveHandler (enable / disable) ----------------------------

func TestSetPluginActiveHandler_MissingID_400(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	h := handleEnablePlugin(&common.Deps{})
	req := httptest.NewRequest(http.MethodPost, "/api/plugins//enable", nil)
	req.SetPathValue("id", "")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty id, got %d", rec.Code)
	}
}

func TestSetPluginActiveHandler_DisableThenEnableTogglesInstalled(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.toggle", "1.0.0")
	deps := newPluginAPIDeps(t, db, nil)
	if err := deps.Pm.Reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := deps.Pm.Installed["com.test.toggle"]; !ok {
		t.Fatalf("precondition: plugin should be installed and active")
	}

	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	// Disable -> drops out of the active/installed set.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.toggle/disable", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("disable: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.toggle"]; ok {
		t.Fatalf("disabled plugin must not remain in the active set")
	}

	// Enable -> returns to the active/installed set.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.toggle/enable", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.toggle"]; !ok {
		t.Fatalf("re-enabled plugin must return to the active set")
	}
}

// Regression (ut-docs#387): the lifecycle handlers in this file used to
// respond bare {"success":…, "message":…}, not the { "data": …, "error":
// null|"…" } envelope universal-till/CLAUDE.md mandates. Pins both branches
// for setPluginActiveHandler: success carries the message under data with
// error:null, and a genuine failure (closed DB) carries data:null with the
// error message.
func TestSetPluginActiveHandler_ResponseEnvelope(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.envelope", "1.0.0")
	deps := newPluginAPIDeps(t, db, nil)
	if err := deps.Pm.Reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	h := handleDisablePlugin(deps)

	req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.envelope/disable", nil)
	req.SetPathValue("id", "com.test.envelope")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var okResp struct {
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &okResp); err != nil {
		t.Fatalf("decode success envelope: %v (%s)", err, rec.Body.String())
	}
	if okResp.Error != nil {
		t.Fatalf("expected error:null on success, got %v", okResp.Error)
	}
	if okResp.Data.Message == "" {
		t.Fatalf("expected data.message populated, got %+v", okResp)
	}

	// Force the DB-error branch: a closed DB makes SetPluginActive fail.
	db.Close()
	req2 := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.envelope/disable", nil)
	req2.SetPathValue("id", "com.test.envelope")
	rec2 := httptest.NewRecorder()
	h(rec2, req2)
	if rec2.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 with a closed DB, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var errResp struct {
		Data  any    `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode error envelope: %v (%s)", err, rec2.Body.String())
	}
	if errResp.Data != nil {
		t.Fatalf("expected data:null on error, got %v", errResp.Data)
	}
	if !strings.Contains(errResp.Error, "failed to disabled plugin") {
		t.Fatalf("expected the failure reason in error, got %q", errResp.Error)
	}
}

// --- handleUninstallPlugin -------------------------------------------------

func TestHandleUninstallPlugin_EmptyID_400(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	h := handleUninstallPlugin(&common.Deps{})
	req := httptest.NewRequest(http.MethodPost, "/api/plugins//uninstall", nil)
	req.SetPathValue("id", "")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty id, got %d", rec.Code)
	}
}

func TestHandleUninstallPlugin_RemovesInstalledPlugin(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.remove", "2.0.0")
	deps := newPluginAPIDeps(t, db, nil)
	if err := deps.Pm.Reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := deps.Pm.Installed["com.test.remove"]; !ok {
		t.Fatalf("precondition: plugin should be installed")
	}

	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.remove/uninstall", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("uninstall: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.remove"]; ok {
		t.Fatalf("uninstalled plugin must be gone from the active set")
	}
}

// --- handleUpdatePlugin ----------------------------------------------------

func TestHandleUpdatePlugin_MissingID_400(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, nil)
	h := handleUpdatePlugin(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins//update", nil)
	req.SetPathValue("id", "")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty id, got %d", rec.Code)
	}
}

func TestHandleUpdatePlugin_NotInstalled_404(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, nil)
	h := handleUpdatePlugin(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/nope/update", nil)
	req.SetPathValue("id", "nope")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for a plugin that isn't installed, got %d", rec.Code)
	}
}

// A manually imported plugin has no marketplace listing recorded in the
// install-status store, so it cannot be updated from the marketplace: the
// handler must 404 rather than blindly reinstalling.
func TestHandleUpdatePlugin_InstalledButNoListing_404(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.manual", "1.0.0")
	deps := newPluginAPIDeps(t, db, nil)
	if err := deps.Pm.Reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	h := handleUpdatePlugin(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.manual/update", nil)
	req.SetPathValue("id", "com.test.manual")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for a plugin with no marketplace listing, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "marketplace listing") {
		t.Fatalf("expected an explanatory 'no marketplace listing' message, got %q", rec.Body.String())
	}
}

// ut-docs#2131 review (Finding 1): the management page shows an "Update
// available" badge for a file-imported plugin resolved via the catalog's
// author+name fallback (plugins.IndexCatalog), but this handler used to
// 404 unconditionally the moment plugin_install_status had no row for it --
// a dead-end button for exactly the population that badge fix targeted.
// applyPluginUpdate must now also try resolveListingViaCatalog before
// giving up. This asserts it gets PAST ErrPluginUpdateNoListing (it still
// fails later, since there's no real download-token/artifact server behind
// the fake catalog endpoint -- that's the existing install pipeline's own
// concern, not this fix's) rather than 404ing immediately as before.
func TestApplyPluginUpdate_NoListingButCatalogMatchFound_PastNoListingGate(t *testing.T) {
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)

	m := &plugins.Manifest{
		ID:            "com.test.fileimport",
		Name:          "Loyalty Plugin",
		Author:        "Acme Inc",
		Version:       "1.0.0",
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
	}
	if err := plugins.PersistManifest(t.Context(), db, m, plugins.InstallOptions{
		TrustLevel: "untrusted",
		Uploader:   "test",
	}); err != nil {
		t.Fatalf("seed installed plugin: %v", err)
	}
	// Deliberately no plugin_install_status row -- this is the file-import case.

	mp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/catalog/plugins" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"plugins":[{"id":"listing-acme","name":"Loyalty Plugin","developer_id":"Acme Inc","version":"1.1.0"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer mp.Close()

	cfg := basePluginCfg()
	cfg.Marketplace = config.MarketplaceConfig{EndpointURL: mp.URL}
	client := marketplace.NewClient(&cfg.Marketplace)
	catalogRepo, err := marketplace.NewCatalogRepository(client, t.TempDir())
	if err != nil {
		t.Fatalf("catalog repo: %v", err)
	}

	deps := newPluginAPIDeps(t, db, cfg)
	deps.CatalogRepo = catalogRepo
	if err := deps.Pm.Reload(t.Context()); err != nil {
		t.Fatalf("reload: %v", err)
	}

	_, _, err = applyPluginUpdate(t.Context(), deps, "com.test.fileimport")
	if err == nil {
		t.Fatal("expected applyPluginUpdate to still fail (no real install-pipeline server), but not with ErrPluginUpdateNoListing")
	}
	if errors.Is(err, ErrPluginUpdateNoListing) {
		t.Fatalf("got ErrPluginUpdateNoListing — the author+name catalog fallback should have found listing-acme: %v", err)
	}
}

// --- handleRollbackPlugin --------------------------------------------------

func TestHandleRollbackPlugin_Validation(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	h := handleRollbackPlugin(&common.Deps{})

	t.Run("empty id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins//rollback", strings.NewReader(`{"version":"1.0.0"}`))
		req.SetPathValue("id", "")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for empty id, got %d", rec.Code)
		}
	})

	t.Run("invalid body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/x/rollback", strings.NewReader(`{not json`))
		req.SetPathValue("id", "x")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid body, got %d", rec.Code)
		}
	})

	t.Run("missing version", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/x/rollback", strings.NewReader(`{"version":""}`))
		req.SetPathValue("id", "x")
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for missing version, got %d", rec.Code)
		}
	})
}

func TestHandleRollbackPlugin_UnknownVersion_500(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.rb", "1.0.0")
	deps := newPluginAPIDeps(t, db, nil)
	h := handleRollbackPlugin(deps)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.rb/rollback", strings.NewReader(`{"version":"9.9.9"}`))
	req.SetPathValue("id", "com.test.rb")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when the target version isn't stored on disk, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- handleListPluginVersions ----------------------------------------------

func TestHandleListPluginVersions_MissingID_400(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	h := handleListPluginVersions(&common.Deps{})
	req := httptest.NewRequest(http.MethodGet, "/api/plugins//versions", nil)
	req.SetPathValue("id", "")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty id, got %d", rec.Code)
	}
}

func TestHandleListPluginVersions_NoSnapshots_200Empty(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.rb", "1.0.0")
	deps := newPluginAPIDeps(t, db, nil)
	h := handleListPluginVersions(deps)
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/com.test.rb/versions", nil)
	req.SetPathValue("id", "com.test.rb")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Data struct {
			Versions []map[string]interface{} `json:"versions"`
		} `json:"data"`
		Error interface{} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Error != nil {
		t.Fatalf("expected no error, got %v", body.Error)
	}
	if body.Data.Versions == nil {
		t.Fatalf("expected versions to be an empty array, got null: %s", rec.Body.String())
	}
	if len(body.Data.Versions) != 0 {
		t.Fatalf("expected no snapshots, got %d", len(body.Data.Versions))
	}
}

func TestHandleListPluginVersions_ReturnsSortedHistoryWithoutLeakingPath(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	// The active (newer) version sorts alphabetically/name-wise BEFORE the
	// older one, opposite of chronological order — this pins the sort to
	// InstalledAt specifically. os.ReadDir returns entries name-ascending,
	// so a test using "1.0.0"/"2.0.0" (where reverse-chronological and
	// reverse-alphabetical happen to agree) would pass even against a
	// sort-by-name-descending bug; this doesn't.
	seedInstalledPlugin(t, db, "com.test.rb", "1.0.0")

	base := paths.Plugins()
	older := filepath.Join(base, "com.test.rb", "versions", "9.0.0")
	newer := filepath.Join(base, "com.test.rb", "versions", "1.0.0")
	if err := os.MkdirAll(older, 0o755); err != nil {
		t.Fatalf("mkdir older: %v", err)
	}
	if err := os.MkdirAll(newer, 0o755); err != nil {
		t.Fatalf("mkdir newer: %v", err)
	}
	oldTime := time.Now().Add(-time.Hour)
	newTime := time.Now()
	if err := os.Chtimes(older, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes older: %v", err)
	}
	if err := os.Chtimes(newer, newTime, newTime); err != nil {
		t.Fatalf("chtimes newer: %v", err)
	}

	deps := newPluginAPIDeps(t, db, nil)
	h := handleListPluginVersions(deps)
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/com.test.rb/versions", nil)
	req.SetPathValue("id", "com.test.rb")
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	if strings.Contains(rec.Body.String(), older) || strings.Contains(rec.Body.String(), newer) {
		t.Fatalf("response must never leak the on-disk snapshot path: %s", rec.Body.String())
	}

	var body struct {
		Data struct {
			Versions []struct {
				Version     string `json:"version"`
				InstalledAt string `json:"installed_at"`
				IsActive    bool   `json:"is_active"`
			} `json:"versions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Data.Versions) != 2 {
		t.Fatalf("expected 2 versions, got %d: %s", len(body.Data.Versions), rec.Body.String())
	}
	if body.Data.Versions[0].Version != "1.0.0" {
		t.Fatalf("expected most-recent-first order, got %+v", body.Data.Versions)
	}
	if !body.Data.Versions[0].IsActive {
		t.Fatalf("expected the active install's version to be flagged active: %+v", body.Data.Versions[0])
	}
	if body.Data.Versions[1].IsActive {
		t.Fatalf("expected the non-active version to not be flagged active: %+v", body.Data.Versions[1])
	}
}

// --- handleCheckUpdates ----------------------------------------------------

func TestHandleCheckUpdates_NoCatalog_503(t *testing.T) {
	t.Setenv("UT_AUTH", "off")              // behaviour, not the ut-docs#3079 permission gate
	h := handleCheckUpdates(&common.Deps{}) // CatalogRepo nil
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/check-updates", nil)
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when the marketplace catalog isn't configured, got %d", rec.Code)
	}
}

func TestHandleCheckUpdates_NoInstalledPlugins_200Empty(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // behaviour, not the ut-docs#3079 permission gate
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, nil)
	deps.CatalogRepo = newCatalogRepoWithSnapshot(t, marketplace.CatalogSnapshot{})
	h := handleCheckUpdates(deps)
	req := httptest.NewRequest(http.MethodGet, "/api/plugins/check-updates", nil)
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Count int `json:"count"`
		} `json:"data"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("expected error:null on success, got %v", resp.Error)
	}
	if resp.Data.Count != 0 {
		t.Fatalf("expected 0 updates, got %+v", resp)
	}
}

// --- handleImportFromFile --------------------------------------------------

func TestHandleImportFromFile_MissingFile_400(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, nil)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("trust_level", "untrusted")
	mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/import-from-file", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when plugin_file is absent, got %d", rec.Code)
	}
}

// TDD / trust boundary: when a marketplace public key IS configured, importing a
// bundle whose manifest carries an INVALID Ed25519 signature must be rejected —
// CLAUDE.md: "Never run an unverified plugin." The handler previously always
// constructed the verifier with an empty key (NewManifestVerifier("")), so the
// configured key was ignored and the signature was never checked: a tampered
// bundle imported cleanly. This test failed (200 + installed) before the fix
// and passes (400 + not installed) after passing d.Cfg.Marketplace.PublicKey.
func TestHandleImportFromFile_RejectsInvalidSignatureWhenPublicKeyConfigured(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = hex.EncodeToString(pub)

	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	m := plugins.Manifest{
		ID:            "com.test.badsig",
		Name:          "Bad Sig",
		Version:       "1.0.0",
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
		Signature:     hex.EncodeToString(make([]byte, ed25519.SignatureSize)), // valid hex, wrong signature
	}
	bundle := writePluginBundle(t, m)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, bundle, "badsig.tar.gz", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an invalid signature against the configured key, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.badsig"]; ok {
		t.Fatalf("a plugin failing signature verification must not be installed")
	}
}

func TestHandleImportFromFile_AcceptsValidSignatureWhenPublicKeyConfigured(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	m, pubHex := signedManifest(t, "com.test.goodsig", "1.0.0")
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = pubHex

	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	bundle := writePluginBundle(t, m)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, bundle, "goodsig.tar.gz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for a correctly signed bundle, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.goodsig"]; !ok {
		t.Fatalf("a correctly signed plugin should be installed")
	}
}

// ADR-0158: with no marketplace key at all the till cannot verify anything,
// so "Import from file" refuses — even with skip_signature=true — instead of
// importing unsigned (the old offline/dev fallback). The operator gets the
// translated no-key reason, not raw Go error text. Only a -tags devplugins
// build keeps the old behaviour.
func TestHandleImportFromFile_NoPublicKeyRefusesImport(t *testing.T) {
	if plugins.UnsignedPluginsAllowed() {
		t.Skip("a -tags devplugins build imports unsigned bundles with no key")
	}
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	setCompiledMarketplaceKey(t, "")
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, nil) // cfg has empty Marketplace.PublicKey
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	m := plugins.Manifest{
		ID:            "com.test.unsigned",
		Name:          "Unsigned",
		Version:       "1.0.0",
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
	}
	bundle := writePluginBundle(t, m)
	for _, fields := range []map[string]string{nil, {"skip_signature": "true"}} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, importRequest(t, bundle, "unsigned.tar.gz", fields))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("fields %v: expected 400 with no key configured, got %d: %s", fields, rec.Code, rec.Body.String())
		}
		if want := httpx.T("en", "plugins.error.import_no_key") + "\n"; rec.Body.String() != want {
			t.Fatalf("fields %v: expected the translated no-key message, got %q", fields, rec.Body.String())
		}
		if _, ok := deps.Pm.Installed["com.test.unsigned"]; ok {
			t.Fatalf("fields %v: nothing may be installed when the till has no key", fields)
		}
	}
}

// A broken configured key used to fall back to a nil verifier, which
// imported the bundle unverified. It must refuse instead (ADR-0158).
func TestHandleImportFromFile_InvalidConfiguredKeyRefusesImport(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	setCompiledMarketplaceKey(t, "")
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = "not-a-hex-key"
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	m := plugins.Manifest{
		ID:            "com.test.badkey",
		Name:          "Bad Key",
		Version:       "1.0.0",
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, writePluginBundle(t, m), "badkey.tar.gz", nil))
	if rec.Code == http.StatusOK {
		t.Fatalf("an invalid configured key must refuse the import, got 200: %s", rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.badkey"]; ok {
		t.Fatalf("nothing may be installed when the verifier cannot be built")
	}
}

// The compiled-in key is the only key a release till trusts: a bundle signed
// with it imports even when the config carries a different key, and a bundle
// signed with the config's key is refused (ADR-0158).
func TestHandleImportFromFile_CompiledKeyWinsOverConfiguredKey(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	good, compiledHex := signedManifest(t, "com.test.compiledkey", "1.0.0")
	other, otherHex := signedManifest(t, "com.test.configkey", "1.0.0")
	setCompiledMarketplaceKey(t, compiledHex)
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = otherHex

	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, writePluginBundle(t, good), "good.tar.gz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("bundle signed with the compiled key: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, writePluginBundle(t, other), "other.tar.gz", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bundle signed with the configured (non-compiled) key: expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.configkey"]; ok {
		t.Fatalf("a bundle signed with a key other than the compiled one must not be installed")
	}
}

// signManifestWithTestKey signs m with a fresh Ed25519 key, the way the
// marketplace does, and returns the signed manifest and the public key hex.
func signManifestWithTestKey(t *testing.T, m plugins.Manifest) (plugins.Manifest, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	m.Signature, m.ContentDigest, m.ContentSignature = "", "", ""
	signPluginManifest(t, &m, priv, nil) // writePluginBundle packs manifest.json only
	return m, hex.EncodeToString(pub)
}

// setCompiledMarketplaceKey overrides the -ldflags key for one test.
func setCompiledMarketplaceKey(t *testing.T, hexKey string) {
	t.Helper()
	orig := buildinfo.MarketplacePublicKey
	buildinfo.MarketplacePublicKey = hexKey
	t.Cleanup(func() { buildinfo.MarketplacePublicKey = orig })
}

// TDD arc for ut-docs#2132: with a public key configured, importing a bundle
// whose manifest carries no signature at all used to answer with the raw Go
// error text ("Import failed: manifest verification failed: manifest
// validation failed: 1 errors") — a bare count naming neither the problem
// nor a next step. This pins the fix: the response body is the translated,
// operator-comprehensible "unsigned" message (which points at the Plugin
// Store / Export route), not the technical error, and the plugin is not
// installed.
func TestHandleImportFromFile_UnsignedBundleWithKeyConfiguredShowsLocalizedReason(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = hex.EncodeToString(pub)

	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	m := plugins.Manifest{
		ID:            "com.test.unsignedwithkey",
		Name:          "Unsigned With Key",
		Version:       "1.0.0",
		Entrypoint:    "./plugin",
		Runtime:       "go",
		CanonicalType: "page",
		DeviceArch:    "any",
		// deliberately no Signature
	}
	bundle := writePluginBundle(t, m)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, bundle, "unsignedwithkey.tar.gz", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an unsigned bundle with a key configured, got %d: %s", rec.Code, rec.Body.String())
	}
	wantMsg := httpx.T("en", "plugins.error.import_unsigned") + "\n" // http.Error appends a newline
	if rec.Body.String() != wantMsg {
		t.Fatalf("expected the translated unsigned-bundle message, got: %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "manifest validation failed") {
		t.Fatalf("operator response must not leak the raw Go error text: %q", rec.Body.String())
	}
	if _, ok := deps.Pm.Installed["com.test.unsignedwithkey"]; ok {
		t.Fatalf("an unsigned bundle must not be installed when a key is configured")
	}
}

// --- handleExportPlugin (success path) -------------------------------------

// Round-trip: a signed bundle imported through import-from-file lands on disk in
// the layout the exporter reads, so export streams it straight back as a
// downloadable .tar.gz with the bundle checksum header set.
func TestHandleExportPlugin_StreamsImportedBundle(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	m, pubHex := signedManifest(t, "com.test.export", "3.1.4")
	cfg := basePluginCfg()
	cfg.Marketplace.PublicKey = pubHex

	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, deps)

	bundle := writePluginBundle(t, m)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, importRequest(t, bundle, "export.tar.gz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("import precondition failed: %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/com.test.export/export?version=3.1.4", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("export: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("expected application/gzip, got %q", ct)
	}
	if rec.Header().Get("X-Bundle-SHA256") == "" {
		t.Fatalf("expected X-Bundle-SHA256 header on the exported bundle")
	}
	if rec.Body.Len() == 0 {
		t.Fatalf("expected a non-empty exported bundle")
	}
}

// ut-docs#2891 security review M2: the path id and the body version reached
// filepath.Join in RollbackManager unvalidated. The handlers now refuse an
// unsafe id or version with 400 before touching the disk or the DB.
func TestPluginPathHandlers_RejectTraversal_400(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	seedInstalledPlugin(t, db, "com.test.rb", "1.0.0")
	deps := newPluginAPIDeps(t, db, nil)

	badIDs := []string{"..", "%2e%2e", "../com.other.plugin", "com.test.rb/../..", `..\x`}
	for _, id := range badIDs {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/x/rollback", strings.NewReader(`{"version":"1.0.0"}`))
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		handleRollbackPlugin(deps)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("rollback id %q: status %d, want 400", id, rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/plugins/x/versions", nil)
		req.SetPathValue("id", id)
		rec = httptest.NewRecorder()
		handleListPluginVersions(deps)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("versions id %q: status %d, want 400", id, rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/plugins/x/export?version=1.0.0", nil)
		req.SetPathValue("id", id)
		rec = httptest.NewRecorder()
		handleExportPlugin(deps)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("export id %q: status %d, want 400", id, rec.Code)
		}
	}

	for _, v := range []string{"../../com.other.plugin/1.0.0", "..", "%2e%2e", "/etc/passwd"} {
		body, _ := json.Marshal(map[string]string{"version": v})
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/com.test.rb/rollback", bytes.NewReader(body))
		req.SetPathValue("id", "com.test.rb")
		rec := httptest.NewRecorder()
		handleRollbackPlugin(deps)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("rollback version %q: status %d, want 400", v, rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/plugins/com.test.rb/export?version="+url.QueryEscape(v), nil)
		req.SetPathValue("id", "com.test.rb")
		rec = httptest.NewRecorder()
		handleExportPlugin(deps)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("export version %q: status %d, want 400", v, rec.Code)
		}
	}
}

// ut-docs#2891 M2 sweep: uninstall's hand-rolled "/, \ or .." check let the
// id "." through, and the handler then RemoveAll'd paths.Plugins()/"." —
// every installed plugin's files. It now uses the shared validator.
func TestHandleUninstallPlugin_DotID_400_KeepsPluginFiles(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	deps := newPluginAPIDeps(t, db, nil)
	keep := filepath.Join(paths.Plugins(), "com.test.keep", "1.0.0", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{".", "COM.TEST.KEEP", "-x"} {
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/x/uninstall", nil)
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		handleUninstallPlugin(deps)(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("uninstall id %q: status %d, want 400", id, rec.Code)
		}
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("uninstall id %q removed another plugin's files: %v", id, err)
		}
	}
}
