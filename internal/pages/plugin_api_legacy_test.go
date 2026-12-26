package pages

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// --- helpers for the legacy inline handlers in registerPluginAPI ----------
//
// These endpoints (permissions grant/revoke, trust) predate the T017
// lifecycle handlers and are not wired to any UI template. They still
// ship, so their contract (gates, validation, error mapping) is pinned here.
//
// /api/plugins/upload and /api/plugins/marketplace/install used to live
// here too. Both were known half-implementations (ut-docs QUEUE-ARCHIVE.md,
// 2026-07-30 finding): they persisted a manifest DB row but deleted the
// downloaded artifact and extracted nothing, so the "installed" plugin had
// no runnable code — and neither performed any Ed25519 manifest-signature
// verification (they checked only a caller/catalog-supplied SHA256), in
// direct contradiction of this repo's "never run an unverified plugin"
// rule. Confirmed unreferenced by any UI template, JS, or other repo, and
// with the 2026-07-30 finding already recommending removal, ut-docs#480
// removed both rather than bolting Ed25519 + real extraction onto
// intentionally-dead code — see TestLegacyInstallEndpoints_Removed below.

// legacyCatalogPlugin is one entry the stub marketplace catalog serves.
type legacyCatalogPlugin struct {
	ListingID   string `json:"listing_id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	ArtifactURL string `json:"artifact_url"`
	SHA256      string `json:"sha256"`
}

// legacyMarketplaceStub serves /v1/catalog/plugins with the given entries and
// /artifact/<listing_id> with the given payloads.
func legacyMarketplaceStub(t *testing.T, plugins []legacyCatalogPlugin, artifacts map[string][]byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/catalog/plugins":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"plugins": plugins})
		case strings.HasPrefix(r.URL.Path, "/artifact/"):
			id := strings.TrimPrefix(r.URL.Path, "/artifact/")
			body, ok := artifacts[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sha256Hex is a shared test helper (also used by sync_plugins_test.go).
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// newLegacyMux builds a mux with registerPluginAPI wired to a real-schema DB
// and the given marketplace endpoint.
func newLegacyMux(t *testing.T, endpointURL string) (*http.ServeMux, *common.Deps) {
	t.Helper()
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	cfg := basePluginCfg()
	cfg.Marketplace = config.MarketplaceConfig{EndpointURL: endpointURL}
	d := newPluginAPIDeps(t, db, cfg)
	mux := http.NewServeMux()
	registerPluginAPI(mux, d)
	return mux, d
}

// --- /api/plugins/upload and /api/plugins/marketplace/install: removed ----
//
// ut-docs#480: both endpoints installed a plugin verifying only a
// caller/catalog-supplied SHA256 — no Ed25519 manifest-signature check at
// all, in direct contradiction of this repo's "never run an unverified
// plugin" rule — and (per the 2026-07-30 QUEUE-ARCHIVE.md finding) never
// actually produced a runnable plugin in the first place, since the
// downloaded artifact was deleted and nothing was ever extracted. Neither
// was reachable from any UI template, JS, or other repo. Rather than bolt
// real Ed25519 verification and extraction onto intentionally-dead code,
// both routes were deleted outright: the marketplace-listing install flow
// they duplicated already exists, fully Ed25519-verified, at
// POST /api/plugins/install-from-marketplace (handleInstallFromMarketplace).
// This is a stronger guarantee than "rejects a bad signature" — there is no
// unverified *legacy* install route left (import-from-file and the store
// API are separate, existing routes, both Ed25519-verified in their normal
// path, unaffected by this change).
// Both requests below are built to be forms the OLD handlers would have
// happily accepted and installed (matching catalog entry + correct
// checksum, or a fully-populated field set) — an unknown id would 404
// under the old code too and prove nothing. Only a request the old code
// would have returned 200 for, now returning 404, demonstrates the route
// itself is gone rather than just still rejecting this particular input.
func TestLegacyInstallEndpoints_Removed(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	artifact := []byte("would-have-installed artifact")
	pluginsList := []legacyCatalogPlugin{{
		ListingID: "com.test.wouldinstall",
		Name:      "Would Install Plugin",
		Version:   "1.0.0",
	}}
	srv := legacyMarketplaceStub(t, pluginsList, map[string][]byte{"com.test.wouldinstall": artifact})
	pluginsList[0].ArtifactURL = srv.URL + "/artifact/com.test.wouldinstall"
	pluginsList[0].SHA256 = sha256Hex(artifact)
	mux, _ := newLegacyMux(t, srv.URL)

	if rec := postForm(mux, "/api/plugins/upload", url.Values{"id": {"com.test.wouldinstall"}}, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/plugins/upload (catalog-matched, correct checksum) = %d, want 404 (route must not exist)", rec.Code)
	}

	rec := postForm(mux, "/api/plugins/marketplace/install", url.Values{
		"id":          {"com.test.wouldinstall"},
		"version":     {"1.0.0"},
		"package_url": {pluginsList[0].ArtifactURL},
		"sha256":      {pluginsList[0].SHA256},
	}, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /api/plugins/marketplace/install (fully valid form) = %d, want 404 (route must not exist)", rec.Code)
	}
}

// --- permissions grant/revoke and trust level ------------------------------

func TestLegacyPermissions_GrantRevoke(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv := legacyMarketplaceStub(t, nil, nil)
	mux, d := newLegacyMux(t, srv.URL)
	seedInstalledPlugin(t, d.Db, "com.test.perms", "1.0.0")

	// Method + validation gates.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/permissions/grant", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET grant = %d, want 405", rec.Code)
	}
	if rec := postForm(mux, "/api/plugins/permissions/grant", url.Values{"plugin_id": {"com.test.perms"}}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("grant without permission = %d, want 400", rec.Code)
	}
	if rec := postForm(mux, "/api/plugins/permissions/revoke", url.Values{"permission": {"pos.read"}}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("revoke without plugin_id = %d, want 400", rec.Code)
	}

	// Granting a permission the plugin never declared must fail — the domain
	// layer only flips pre-declared permission rows, it never invents one.
	// ut-docs#945: this used to leak the raw "permission pos.read not found
	// for plugin com.test.perms" Go error via http.Error(w, err.Error(),
	// ...) instead of a translated message — assert both that the localized
	// fallback shows AND that the raw text is gone.
	undeclared := url.Values{"plugin_id": {"com.test.perms"}, "permission": {"pos.read"}}
	rec = postForm(mux, "/api/plugins/permissions/grant", undeclared, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("grant of undeclared permission = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Could not grant the permission") {
		t.Fatalf("grant error body = %q, want the localized grant-failed message", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "not found for plugin") {
		t.Fatalf("grant error body leaked raw error text: %q", rec.Body.String())
	}

	// Same class of failure on the revoke side (ut-docs#945).
	revokeUndeclared := url.Values{"plugin_id": {"com.test.perms"}, "permission": {"pos.write"}}
	rec = postForm(mux, "/api/plugins/permissions/revoke", revokeUndeclared, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("revoke of undeclared permission = %d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Could not revoke the permission") {
		t.Fatalf("revoke error body = %q, want the localized revoke-failed message", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "not found for plugin") {
		t.Fatalf("revoke error body leaked raw error text: %q", rec.Body.String())
	}

	// Declare the permission (as a manifest install would), then grant.
	if _, err := d.Db.Exec(`INSERT INTO plugin_permissions(id, plugin_id, permission, granted) VALUES ('perm-1','com.test.perms','pos.read',0)`); err != nil {
		t.Fatalf("seed declared permission: %v", err)
	}

	// Grant persists granted=1.
	form := url.Values{"plugin_id": {"com.test.perms"}, "permission": {"pos.read"}}
	if rec := postForm(mux, "/api/plugins/permissions/grant", form, nil); rec.Code != http.StatusOK {
		t.Fatalf("grant = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var granted int
	if err := d.Db.QueryRow(`SELECT granted FROM plugin_permissions WHERE plugin_id='com.test.perms' AND permission='pos.read'`).Scan(&granted); err != nil {
		t.Fatalf("granted permission row missing: %v", err)
	}
	if granted != 1 {
		t.Fatalf("granted = %d, want 1", granted)
	}

	// Revoke flips it back.
	if rec := postForm(mux, "/api/plugins/permissions/revoke", form, nil); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if err := d.Db.QueryRow(`SELECT granted FROM plugin_permissions WHERE plugin_id='com.test.perms' AND permission='pos.read'`).Scan(&granted); err != nil {
		t.Fatalf("permission row missing after revoke: %v", err)
	}
	if granted != 0 {
		t.Fatalf("granted after revoke = %d, want 0", granted)
	}
}

func TestLegacyTrustLevel_UpdateAndValidation(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv := legacyMarketplaceStub(t, nil, nil)
	mux, d := newLegacyMux(t, srv.URL)
	seedInstalledPlugin(t, d.Db, "com.test.trust", "1.0.0")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/trust", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET trust = %d, want 405", rec.Code)
	}
	if rec := postForm(mux, "/api/plugins/trust", url.Values{"plugin_id": {"com.test.trust"}}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("trust without level = %d, want 400", rec.Code)
	}
	// An out-of-vocabulary trust level is rejected by the domain layer.
	// ut-docs#945: this used to leak the raw "invalid trust level: royal
	// (must be untrusted, verified, trusted, or revoked)" Go error via
	// http.Error(w, err.Error(), ...) — assert the localized fallback shows
	// and the raw text is gone.
	rec = postForm(mux, "/api/plugins/trust", url.Values{"plugin_id": {"com.test.trust"}, "trust_level": {"royal"}}, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid trust level = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Could not update the trust level") {
		t.Fatalf("invalid trust level error body = %q, want the localized trust-update-failed message", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "invalid trust level") {
		t.Fatalf("invalid trust level error body leaked raw error text: %q", rec.Body.String())
	}

	// "trusted" is the marketplace-only level (ut-docs#7056): a manager is refused it.
	if rec := postForm(mux, "/api/plugins/trust", url.Values{"plugin_id": {"com.test.trust"}, "trust_level": {"trusted"}}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("manager trust=trusted = %d, want 400", rec.Code)
	}
	if rec := postForm(mux, "/api/plugins/trust", url.Values{"plugin_id": {"com.test.trust"}, "trust_level": {"verified"}}, nil); rec.Code != http.StatusOK {
		t.Fatalf("trust update = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var trust string
	if err := d.Db.QueryRow(`SELECT trust_level FROM plugins WHERE id='com.test.trust'`).Scan(&trust); err != nil {
		t.Fatalf("plugin row missing: %v", err)
	}
	if trust != "verified" {
		t.Fatalf("trust_level = %q, want verified", trust)
	}
}

// ut-docs#945: the grant/revoke/trust handlers' own r.ParseForm() call used
// to leak the raw Go error via http.Error(w, err.Error(), ...) when the
// request body was genuinely unparseable. "%zz" is invalid percent-encoding
// -- the same technique TestCreateStockReceipt_MalformedFormBody
// (inventory_api_test.go) uses to force a real url.ParseQuery failure.
func TestLegacyPermissionsAndTrust_MalformedFormBodyIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv := legacyMarketplaceStub(t, nil, nil)

	cases := []struct {
		name string
		path string
	}{
		{"grant", "/api/plugins/permissions/grant"},
		{"revoke", "/api/plugins/permissions/revoke"},
		{"trust", "/api/plugins/trust"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mux, _ := newLegacyMux(t, srv.URL)
			req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader("%zz"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s with an unparseable form body = %d, want 400: %s", c.name, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "The request could not be read") {
				t.Fatalf("%s malformed-form error body = %q, want the localized malformed-form message", c.name, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "invalid URL escape") {
				t.Fatalf("%s malformed-form error body leaked raw error text: %q", c.name, rec.Body.String())
			}
		})
	}
}

// Reader bug 2026-12-13: a manager could Revoke device:tap_to_pay from the
// on-reader app, killing card payment there with no hint. The two
// permissions the built-in reader needs stay granted on the reader channel.
func TestReaderChannel_CannotRevokeTapPermissions(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv := legacyMarketplaceStub(t, nil, nil)
	mux, d := newLegacyMux(t, srv.URL)
	seedInstalledPlugin(t, d.Db, "com.test.tap", "1.0.0")
	for i, p := range []string{plugins.TapDevicePermission, plugins.BrokerNetPermission} {
		if _, err := d.Db.Exec(`INSERT INTO plugin_permissions(id, plugin_id, permission, granted) VALUES (?, 'com.test.tap', ?, 1)`, "rp"+string(rune('a'+i)), p); err != nil {
			t.Fatal(err)
		}
	}
	revoke := func(p string) int {
		return postForm(mux, "/api/plugins/permissions/revoke", url.Values{"plugin_id": {"com.test.tap"}, "permission": {p}}, nil).Code
	}
	if c := revoke(plugins.TapDevicePermission); c != http.StatusOK {
		t.Fatalf("off the reader channel the revoke must still work, got %d", c)
	}
	if _, err := d.Db.Exec(`UPDATE plugin_permissions SET granted=1`); err != nil {
		t.Fatal(err)
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	for _, p := range []string{plugins.TapDevicePermission, plugins.BrokerNetPermission} {
		if c := revoke(p); c != http.StatusForbidden {
			t.Errorf("revoke %s on the reader = %d, want 403", p, c)
		}
	}
	var granted int
	_ = d.Db.QueryRow(`SELECT COUNT(*) FROM plugin_permissions WHERE plugin_id='com.test.tap' AND granted=1`).Scan(&granted)
	if granted != 2 {
		t.Fatalf("%d permissions still granted, want 2", granted)
	}
	if c := postForm(mux, "/api/plugins/permissions/revoke", url.Values{"plugin_id": {"com.test.tap"}, "permission": {"pos.read"}}, nil).Code; c == http.StatusForbidden {
		t.Error("other permissions must not be locked on the reader")
	}
}

// ut-docs#8546: the runtime read the network permission at a plugin sync only.
// A card plugin allowed after that kept the 2 s of a plugin without network:
// its first payment was cut off and ended as "may have been charged".
func TestPluginGrant_NetworkTimeFollowsAtOnce(t *testing.T) {
	for _, perm := range []string{"net:api.example.com", "tcp:192.168.1.50:20007"} {
		t.Run(perm, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newLegacyMux(t, legacyMarketplaceStub(t, nil, nil).URL)
			const id = "com.test.card"
			seedInstalledPlugin(t, dp.Db, id, "1.0.0")
			for _, q := range []string{
				`UPDATE plugins SET runtime = 'wasm', is_active = 1 WHERE id = ?1`,
				`INSERT INTO plugin_permissions(id, plugin_id, permission, granted) VALUES ('net', ?1, '` + perm + `', 0)`,
			} {
				if _, err := dp.Db.Exec(q, id); err != nil {
					t.Fatal(err)
				}
			}
			dp.Pm = &plugins.Manager{Wasm: plugins.NewWasmRuntime(t.TempDir())}
			dp.Pm.Wasm.Sync(t.Context(), dp.Db)
			if dp.Pm.Wasm.NetworkTime(id) {
				t.Fatal("network time before the permission is granted")
			}
			form := url.Values{"plugin_id": {id}, "permission": {perm}}
			if rec := postForm(mux, "/api/plugins/permissions/grant", form, nil); rec.Code != http.StatusOK {
				t.Fatalf("grant: %d %s", rec.Code, rec.Body.String())
			}
			if !dp.Pm.Wasm.NetworkTime(id) {
				t.Fatal("no network time after the grant: the first payment is cut off after 2 s")
			}
			if rec := postForm(mux, "/api/plugins/permissions/revoke", form, nil); rec.Code != http.StatusOK {
				t.Fatalf("revoke: %d %s", rec.Code, rec.Body.String())
			}
			if dp.Pm.Wasm.NetworkTime(id) {
				t.Fatal("network time stays after the revoke")
			}
		})
	}
}
