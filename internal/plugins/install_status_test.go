package plugins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/web/locales"
	_ "modernc.org/sqlite"
)

func TestClassifyInstallError(t *testing.T) {
	tests := []struct {
		name      string
		err       string
		key       string
		retryable bool
	}{
		{name: "incompatible", err: "Incompatible architecture: plugin requires linux/arm64, system is linux/amd64", key: "plugins.install.error.incompatible", retryable: false},
		{name: "invalid package", err: "signature mismatch between marketplace metadata and manifest", key: "plugins.install.error.invalid_package", retryable: false},
		{name: "configuration", err: "marketplace public key not configured", key: "plugins.install.error.configuration", retryable: false},
		{name: "generic retryable", err: "request failed: dial tcp timeout", key: "plugins.install.error.retryable", retryable: true},
		// ut-docs#169: a payment key/label collision is a permanent failure
		// (retrying with the same manifest always fails the same way) until
		// the plugin author picks a different key/label — must not fall
		// into the generic retryable bucket.
		{name: "payment key collides with built-in", err: `payment entry key "cash" collides with an existing built-in or shop-configured tender — pick a plugin-specific key`, key: "plugins.install.error.payment_conflict", retryable: false},
		{name: "payment key owned by uninstalled plugin", err: `payment entry key "shared" belongs to plugin com.gone.pay, which is no longer installed — its tender row is retained for sales history; reinstall it or pick a different key`, key: "plugins.install.error.payment_conflict", retryable: false},
		{name: "payment key owned by another plugin", err: `payment entry key "shared" is already provided by plugin com.other.pay — pick a different key`, key: "plugins.install.error.payment_conflict", retryable: false},
		{name: "payment label collides with built-in", err: `payment entry label "Cash" collides with an existing built-in or shop-configured tender's name — pick a distinct label`, key: "plugins.install.error.payment_conflict", retryable: false},
		{name: "payment label owned by uninstalled plugin", err: `payment entry label "Shared Label" belongs to plugin com.gone.pay, which is no longer installed — its tender row is retained for sales history; reinstall it or pick a different label`, key: "plugins.install.error.payment_conflict", retryable: false},
		{name: "payment label owned by another plugin", err: `payment entry label "Shared Label" is already used by plugin com.other.pay — pick a distinct label`, key: "plugins.install.error.payment_conflict", retryable: false},
		// Production never hands ClassifyInstallError the bare
		// validatePaymentEntryKeys error — installer_marketplace.go wraps it
		// as "persist plugin manifest: %w" first. Pin the wrapped shape too:
		// the existing "manifest validation" case a few lines above matches
		// on a substring of that same wrapper text, so a future wording
		// change to either case could silently make this one unreachable
		// while every other test here stays green (review finding, ut-docs#169).
		{name: "payment key conflict, wrapped as production sends it", err: `persist plugin manifest: payment entry key "shared" belongs to plugin com.gone.pay, which is no longer installed — its tender row is retained for sales history; reinstall it or pick a different key`, key: "plugins.install.error.payment_conflict", retryable: false},
		// ut-docs#472: a page entry key collision is the same permanent-
		// failure shape as the payment case above.
		{name: "page key owned by another plugin", err: `page entry key "shared" is already provided by plugin com.other.page — pick a different key`, key: "plugins.install.error.page_conflict", retryable: false},
		{name: "page key conflict, wrapped as production sends it", err: `persist plugin manifest: page entry key "shared" is already provided by plugin com.other.page — pick a different key`, key: "plugins.install.error.page_conflict", retryable: false},
		// ut-docs#499: a page entry route collision — same permanent-failure
		// shape, a distinct namespace from the key case above.
		{name: "page route owned by another plugin", err: `page entry route "/plugin/docs" is already provided by plugin com.other.page — pick a different route`, key: "plugins.install.error.page_route_conflict", retryable: false},
		{name: "page route conflict, wrapped as production sends it", err: `persist plugin manifest: page entry route "/plugin/docs" is already provided by plugin com.other.page — pick a different route`, key: "plugins.install.error.page_route_conflict", retryable: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			failure := ClassifyInstallError(assertErr(tc.err), true)
			if failure.MessageKey != tc.key {
				t.Fatalf("message key = %q, want %q", failure.MessageKey, tc.key)
			}
			if failure.Retryable != tc.retryable {
				t.Fatalf("retryable = %v, want %v", failure.Retryable, tc.retryable)
			}
			if failure.Message == "" {
				t.Fatalf("expected safe human-readable message")
			}
		})
	}
}

// TestClassifyInstallError_NotEntitled pins the fix for the review finding
// on ut-docs#673: a not_entitled *marketplace.APIError reached every install
// path EXCEPT the store/download handler (which checks it directly) as the
// generic "download failed" / plugins.install.error.retryable — including
// the live Update button on /plugins, offering a Retry that can never
// succeed for a paid listing needing approval. Uses errors.As, not string
// matching, since it's the actual error type, and must still classify
// correctly when wrapped (every real call site wraps it, e.g. "install: %w").
func TestClassifyInstallError_NotEntitled(t *testing.T) {
	apiErr := &marketplace.APIError{Code: "not_entitled", Message: "store is not entitled to download this plugin"}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"bare APIError", apiErr},
		{"wrapped APIError", fmt.Errorf("install: %w", apiErr)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := ClassifyInstallError(tc.err, true)
			if failure.MessageKey != "plugins.install.error.not_entitled" {
				t.Fatalf("message key = %q, want plugins.install.error.not_entitled", failure.MessageKey)
			}
			if failure.Retryable {
				t.Fatal("retryable = true, want false — retrying an unapproved paid listing can never succeed")
			}
		})
	}
}

// TestClassifyInstallError_ListingNotFound covers ut-docs#703: a genuinely
// unknown/deleted listing (stale catalog cache, a listing removed from the
// marketplace) now reaches ut-cloud as a distinct listing_not_found
// APIError, not the same not_entitled code a real approval gate uses — the
// two need different messages, since there's nothing to approve here, just
// a stale catalog.
func TestClassifyInstallError_ListingNotFound(t *testing.T) {
	apiErr := &marketplace.APIError{Code: "listing_not_found", Message: "plugin listing not found"}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"bare APIError", apiErr},
		{"wrapped APIError", fmt.Errorf("install: %w", apiErr)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := ClassifyInstallError(tc.err, true)
			if failure.MessageKey != "plugins.install.error.not_found" {
				t.Fatalf("message key = %q, want plugins.install.error.not_found", failure.MessageKey)
			}
			if failure.Retryable {
				t.Fatal("retryable = true, want false — retrying a listing that doesn't exist can never succeed")
			}
		})
	}
}

// TestClassifyInstallError_KeysResolveInLocales guards a gap guard-i18n.sh
// can't see (review finding, ut-docs#169): the UI renders a MessageKey via
// {{ T .StatusMessageKey }} — a DYNAMIC key, not a literal `{{ T "..." }}`
// call — so guard-i18n.sh's static template scan never checks any key
// ClassifyInstallError can actually return. Had en.json been missed for a
// new key, CI would still be green and a shop owner would see the raw
// locale key string in a red badge instead of a translated message. T falls
// back to returning the key unchanged when it's missing, which is exactly
// what this test would catch.
func TestClassifyInstallError_KeysResolveInLocales(t *testing.T) {
	i18n, err := config.NewI18nFS(locales.FS, "en")
	if err != nil {
		t.Fatalf("load embedded locales: %v", err)
	}
	keys := []string{
		"plugins.install.error.retryable",
		"plugins.install.error.incompatible",
		"plugins.install.error.cloud_only",
		"plugins.install.error.configuration",
		"plugins.install.error.invalid_package",
		"plugins.install.error.payment_conflict",
		"plugins.install.error.page_conflict",
		"plugins.install.error.page_route_conflict",
		"plugins.install.error.not_entitled",
		"plugins.install.error.not_found",
	}
	for _, key := range keys {
		if got := i18n.T("en", key); got == key {
			t.Errorf("locale key %q has no translation in en.json — ClassifyInstallError can return this key, but it would render as the raw key string in the plugin install-failure badge", key)
		}
	}
}

func TestInstallStatusStoreRoundTrip(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	if _, err := db.Exec(`CREATE TABLE plugin_install_status (
		listing_id TEXT PRIMARY KEY, plugin_id TEXT, plugin_name TEXT,
		target_version TEXT, current_version TEXT, state TEXT NOT NULL,
		message_key TEXT, retryable INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL)`); err != nil {
		t.Fatalf("create plugin_install_status: %v", err)
	}

	store := NewInstallStatusStore(db)
	ctx := context.Background()

	first := InstallStatusRecord{
		ListingID:      "listing-active",
		PluginID:       "com.example.active",
		PluginName:     "Active Plugin",
		TargetVersion:  "1.2.3",
		CurrentVersion: "1.2.3",
		State:          InstallStateActive,
	}
	second := InstallStatusRecord{
		ListingID:      "listing-failed",
		PluginName:     "Failed Plugin",
		TargetVersion:  "2.0.0",
		CurrentVersion: "2.0.0",
		State:          InstallStateFailed,
		MessageKey:     "plugins.install.error.retryable",
		Retryable:      true,
	}

	if err := store.Save(ctx, first); err != nil {
		t.Fatalf("save first record: %v", err)
	}
	if err := store.Save(ctx, second); err != nil {
		t.Fatalf("save second record: %v", err)
	}

	got, ok, err := store.Get(ctx, first.ListingID)
	if err != nil {
		t.Fatalf("get record: %v", err)
	}
	if !ok {
		t.Fatalf("expected persisted record to exist")
	}
	if got.State != InstallStateActive {
		t.Fatalf("state = %q, want %q", got.State, InstallStateActive)
	}
	if got.CurrentVersion != "1.2.3" {
		t.Fatalf("current version = %q, want 1.2.3", got.CurrentVersion)
	}
	if got.UpdatedAt == "" {
		t.Fatalf("expected updated_at to be populated")
	}

	all, err := store.List(ctx)
	if err != nil {
		t.Fatalf("list records: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 records, got %d", len(all))
	}
	if !all[second.ListingID].Retryable {
		t.Fatalf("expected failed status to remain retryable")
	}
	if all[second.ListingID].MessageKey != "plugins.install.error.retryable" {
		t.Fatalf("message key = %q, want retryable key", all[second.ListingID].MessageKey)
	}
}

type testErr string

func (e testErr) Error() string { return string(e) }

func assertErr(message string) error { return testErr(message) }

// TestMarketplaceCodeFailure pins the single marketplace-code -> till-message
// table (ut-docs#3541): the three listing/entitlement codes plus the till-auth
// codes ut-cloud's download-token route can answer. None is retryable.
func TestMarketplaceCodeFailure(t *testing.T) {
	cases := []struct {
		name     string
		code     string
		reason   string
		hasOwner bool
		key      string
		status   int
	}{
		{"not_entitled", "not_entitled", "", true, "plugins.install.error.not_entitled", 403},
		{"listing_not_found", "listing_not_found", "", true, "plugins.install.error.not_found", 404},
		{"registered_required", "registered_required", "", true, "plugins.install.error.registered_required", 403},
		{"store_auth_required", "store_auth_required", "", true, "plugins.install.error.pair_required", 403},
		{"removed, no reason", "device_revoked", "", true, "plugins.install.error.till_removed", 403},
		{"removed, unknown reason", "device_revoked", "whatever", true, "plugins.install.error.till_removed", 403},
		{"replaced", "device_revoked", "replaced", true, "plugins.install.error.till_replaced", 403},
		{"moved", "device_revoked", "moved", true, "plugins.install.error.till_moved", 403},
		{"replaced, unclaimed store", "device_revoked", "replaced", false, "plugins.install.error.till_replaced", 403},
		{"unauthorized, owned", "unauthorized", "", true, "plugins.install.error.pair_again", 403},
		{"token_retired, owned", "token_retired", "", true, "plugins.install.error.pair_again", 403},
		{"device_mismatch, owned", "device_mismatch", "", true, "plugins.install.error.pair_again", 403},
		{"unauthorized, unclaimed", "unauthorized", "", false, "plugins.install.error.register_new", 403},
		{"token_retired, unclaimed", "token_retired", "", false, "plugins.install.error.register_new", 403},
		{"device_mismatch, unclaimed", "device_mismatch", "", false, "plugins.install.error.pair_again", 403},
		{"service_unavailable", "service_unavailable", "", true, "plugins.install.error.service_unavailable", 403},
		{"bundle_unavailable", "bundle_unavailable", "", true, "plugins.install.error.bundle_unavailable", 404},
		{"bundle_invalid", "bundle_invalid", "", true, "plugins.install.error.bundle_invalid", 422},
	}
	for _, tc := range cases {
		for _, wrapped := range []bool{false, true} {
			var err error = &marketplace.APIError{Code: tc.code, Reason: tc.reason, Message: "x"}
			if wrapped {
				err = fmt.Errorf("download: %w", err)
			}
			f, ok := MarketplaceCodeFailure(err, tc.hasOwner)
			if !ok {
				t.Fatalf("%s (wrapped=%v): not mapped", tc.name, wrapped)
			}
			if f.MessageKey != tc.key || f.Retryable || f.Message == "" || f.Status != tc.status {
				t.Errorf("%s (wrapped=%v): got %+v, want key %q non-retryable status %d", tc.name, wrapped, f, tc.key, tc.status)
			}
			if got := ClassifyInstallError(err, tc.hasOwner); got.MessageKey != tc.key || got.Retryable {
				t.Errorf("ClassifyInstallError(%s) = %+v, want key %q non-retryable", tc.name, got, tc.key)
			}
		}
	}
	for _, err := range []error{
		&marketplace.APIError{Code: "something_else"},
		fmt.Errorf("plain failure"),
		nil,
	} {
		if _, ok := MarketplaceCodeFailure(err, true); ok {
			t.Errorf("MarketplaceCodeFailure(%v) mapped, want false", err)
		}
	}
}

func TestClassifyInstallError_NewKeysResolveInLocales(t *testing.T) {
	i18n, err := config.NewI18nFS(locales.FS, "en")
	if err != nil {
		t.Fatalf("load embedded locales: %v", err)
	}
	for _, key := range []string{
		"plugins.install.error.registered_required",
		"plugins.install.error.pair_required",
		"plugins.install.error.pair_again",
		"plugins.install.error.till_removed",
		"plugins.install.error.till_replaced",
		"plugins.install.error.till_moved",
		"plugins.install.error.register_new",
		"plugins.install.error.service_unavailable",
		"plugins.install.error.unreachable",
		"plugins.install.error.download_failed",
		"plugins.install.error.bundle_unavailable",
		"plugins.install.error.bundle_invalid",
		"plugins.install.error.download_unavailable",
	} {
		if got := i18n.T("en", key); got == key {
			t.Errorf("locale key %q missing in en.json", key)
		}
	}
}

// TestClassifyInstallError_Unreachable pins ut-docs#6548: a transport failure
// reaching the marketplace is its own retryable, translated key — not the
// generic one, and never carrying the raw URL/dial text.
func TestClassifyInstallError_Unreachable(t *testing.T) {
	refused := fmt.Errorf("request failed: %w", &url.Error{Op: "Post", URL: "http://x", Err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}})
	cases := []struct {
		name      string
		err       error
		key       string
		retryable bool
	}{
		{"refused", refused, "plugins.install.error.unreachable", true},
		{"dns", fmt.Errorf("request failed: %w", &net.DNSError{IsNotFound: true}), "plugins.install.error.unreachable", true},
		{"deadline", fmt.Errorf("download: %w", context.DeadlineExceeded), "plugins.install.error.unreachable", true},
		{"canceled dial", &url.Error{Op: "Post", URL: "http://x", Err: &net.OpError{Op: "dial", Err: context.Canceled}}, "plugins.install.error.retryable", true},
		{"scheme error only", &url.Error{Op: "Get", URL: "x://y", Err: errors.New("unsupported protocol scheme")}, "plugins.install.error.retryable", true},
		{"marketplace code wins", fmt.Errorf("request failed: %w", &url.Error{Op: "Post", URL: "http://x", Err: &marketplace.APIError{Code: "not_entitled"}}), "plugins.install.error.not_entitled", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := ClassifyInstallError(tc.err, true)
			if f.MessageKey != tc.key || f.Retryable != tc.retryable {
				t.Fatalf("got %+v, want key %q retryable %v", f, tc.key, tc.retryable)
			}
		})
	}
}

// TestClassifyInstallError_ArtifactAnswers pins ut-docs#7996: what the cloud
// answered to the artifact GET (and to token issuance) decides the message
// and whether retrying can help.
func TestClassifyInstallError_ArtifactAnswers(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		key       string
		retryable bool
		status    int
	}{
		{"404 bundle_unavailable", &ArtifactHTTPError{Status: 404, Code: "bundle_unavailable"}, "plugins.install.error.bundle_unavailable", false, 404},
		{"410 bundle_unavailable", &ArtifactHTTPError{Status: 410, Code: "bundle_unavailable"}, "plugins.install.error.bundle_unavailable", false, 404},
		{"422 bundle_invalid", &ArtifactHTTPError{Status: 422, Code: "bundle_invalid"}, "plugins.install.error.bundle_invalid", false, 422},
		{"503 artifact_unavailable", &ArtifactHTTPError{Status: 503, Code: "artifact_unavailable"}, "plugins.install.error.download_unavailable", true, 503},
		{"500 no code", &ArtifactHTTPError{Status: 500}, "plugins.install.error.download_unavailable", true, 503},
		{"408", &ArtifactHTTPError{Status: 408}, "plugins.install.error.download_unavailable", true, 503},
		{"429", &ArtifactHTTPError{Status: 429}, "plugins.install.error.download_unavailable", true, 503},
		{"403 invalid_token", &ArtifactHTTPError{Status: 403, Code: "invalid_token"}, "plugins.install.error.download_failed", true, 0},
		{"400 invalid_request", &ArtifactHTTPError{Status: 400, Code: "invalid_request"}, "plugins.install.error.download_failed", true, 0},
		{"404 no code", &ArtifactHTTPError{Status: 404}, "plugins.install.error.download_failed", true, 0},
		{"418 unknown code", &ArtifactHTTPError{Status: 418, Code: "teapot"}, "plugins.install.error.download_failed", true, 0},
		{"token 404 bundle_unavailable", &marketplace.APIError{Code: "bundle_unavailable"}, "plugins.install.error.bundle_unavailable", false, 404},
		{"token 422 bundle_invalid", &marketplace.APIError{Code: "bundle_invalid", Message: "release integrity metadata is missing or invalid"}, "plugins.install.error.bundle_invalid", false, 422},
		{"token 422 bundle_invalid arch", &marketplace.APIError{Code: "bundle_invalid", Message: "downloadsvc: plugin is not compatible with the requested device architecture"}, "plugins.install.error.incompatible", false, 422},
	}
	for _, tc := range cases {
		err := fmt.Errorf("outer: %w", fmt.Errorf("download failed after 1 attempt(s): %w", tc.err))
		f := ClassifyInstallError(err, true)
		if f.MessageKey != tc.key || f.Retryable != tc.retryable || f.Status != tc.status {
			t.Errorf("%s: got {%s retry=%v status=%d}, want {%s retry=%v status=%d}",
				tc.name, f.MessageKey, f.Retryable, f.Status, tc.key, tc.retryable, tc.status)
		}
		if f.Message == "" {
			t.Errorf("%s: empty English fallback message", tc.name)
		}
	}
}

func TestAckFailureReason_ArtifactHTTPErrorStaysDownloadFailed(t *testing.T) {
	err := fmt.Errorf("download: %w", &ArtifactHTTPError{Status: 404, Code: "bundle_unavailable"})
	if got := ackFailureReason(err); got != "download_failed" {
		t.Fatalf("ackFailureReason = %q, want download_failed (ut-cloud's known set)", got)
	}
}

// ut-docs#7769: boot clearing removes only the FAILED rows of cloud-hosted
// listings. An active row is the listing-to-plugin mapping other code reads
// (sync, updates, revocation), so it is never touched.
func TestClearCloudHostedInstallStatus(t *testing.T) {
	db := openMarketplaceInstallerDB(t)
	defer db.Close()
	ctx := context.Background()
	store := NewInstallStatusStore(db)
	for _, id := range []string{"cloud-1", "cloud-2", "till-1"} {
		if err := store.Save(ctx, InstallStatusRecord{ListingID: id, State: InstallStateFailed, MessageKey: "plugins.install.error.incompatible"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save(ctx, InstallStatusRecord{ListingID: "cloud-active", PluginID: "com.test.cloudactive", State: InstallStateActive}); err != nil {
		t.Fatal(err)
	}
	snap := &marketplace.CatalogSnapshot{Plugins: []marketplace.PluginSummary{
		{ID: "cloud-1", CanonicalType: "channel"},
		{ID: "x", ListingID: "cloud-2", Hosts: []string{"cloud"}, CanonicalType: "integration"},
		{ID: "cloud-active", CanonicalType: "channel"},
		{ID: "till-1", CanonicalType: "theme"},
	}}
	n, err := ClearCloudHostedInstallStatus(ctx, db, snap)
	if err != nil || n != 2 {
		t.Fatalf("cleared %d, err %v; want 2", n, err)
	}
	rows, _ := store.List(ctx)
	if _, ok := rows["till-1"]; !ok {
		t.Fatalf("non-cloud failed row was removed: %v", rows)
	}
	if r, ok := rows["cloud-active"]; !ok || r.State != InstallStateActive {
		t.Fatalf("active row of a cloud listing was removed: %v", rows)
	}
	if len(rows) != 2 {
		t.Fatalf("remaining rows = %v, want till-1 and cloud-active", rows)
	}
	if n, err := ClearCloudHostedInstallStatus(ctx, db, snap); err != nil || n != 0 {
		t.Fatalf("second run cleared %d err %v, want 0", n, err)
	}
	if n, err := ClearCloudHostedInstallStatus(ctx, db, nil); err != nil || n != 0 {
		t.Fatalf("nil snapshot cleared %d err %v", n, err)
	}
}
