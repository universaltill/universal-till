package pages

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0266 E266-1 (Fable review 2026-12-16): the Tap to Pay grant goes only to
// a release signed by the FIRST-PARTY PUBLISHER KEY (never to an id that
// merely carries the reserved prefix), and with several eligible entries only
// to the one a manager chose, never to "the first".

// addTapPlugin seeds another active plugin with a tap entry for provider
// "demo" and the two tap permissions, not granted.
func addTapPlugin(t *testing.T, e *tapSettingsEnv, pluginID, method string) {
	t.Helper()
	seedReaderPlugin(t, e.dp, pluginID, method, false)
	if _, err := e.dp.Db.Exec(`UPDATE plugin_entries SET config_json = '{"tap":true,"provider":"demo"}' WHERE plugin_id = ?`, pluginID); err != nil {
		t.Fatal(err)
	}
	for i, perm := range []string{plugins.TapDevicePermission, plugins.BrokerNetPermission} {
		if _, err := e.dp.Db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES (?, ?, ?, 0)`, method+string(rune('a'+i)), pluginID, perm); err != nil {
			t.Fatal(err)
		}
	}
}

func grantedTo(t *testing.T, e *tapSettingsEnv, pluginID string) bool {
	t.Helper()
	for _, perm := range []string{plugins.TapDevicePermission, plugins.BrokerNetPermission} {
		ok, err := plugins.CheckPermissionGranted(context.Background(), e.dp.Db, pluginID, perm)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			return true
		}
	}
	return false
}

// A look-alike under the reserved prefix that is NOT signed by the
// first-party key is refused; the same entry from a first-party release is
// granted.
func TestTapSettings_GrantNeedsFirstPartyKey(t *testing.T) {
	e := tapSettingsRig(t)
	if _, err := e.dp.Db.Exec(`UPDATE plugin_entries SET config_json = '{}' WHERE plugin_id = ?`, e.plugin); err != nil {
		t.Fatal(err)
	}
	look := plugins.FirstPartyIDPrefix + "payment-lookalike"
	addTapPlugin(t, e, look, "look_tap")

	rec := e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{})
	want(t, rec, 409)
	if grantedTo(t, e, look) {
		t.Fatal("a prefixed id without the first-party key received the tap permissions")
	}

	e.firstParty[look] = true // now its release carries the first-party publisher signature
	resetTapFirstPartyCache()
	rec = e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{})
	want(t, rec, 200)
	if !grantedTo(t, e, look) {
		t.Fatal("a first-party release was not granted")
	}
}

// Two eligible entries: nothing is granted until the manager chooses; the
// choice is a manager action, only an eligible value is accepted, and the
// grant then lands on the chosen plugin, whatever the listing order.
func TestTapSettings_TwoEligible_ManagerChooses(t *testing.T) {
	e := tapSettingsRig(t)
	second := plugins.FirstPartyIDPrefix + "payment-zdemo" // sorts after the rig's plugin
	addTapPlugin(t, e, second, "zdemo_tap")
	e.firstParty[second] = true
	foreign := "com.example.payment-other" // declares tap, never eligible
	addTapPlugin(t, e, foreign, "other_tap")

	page := e.do("manager", "GET", "/settings/tap-to-pay", nil)
	want(t, page, 200, `data-testid="tap-choice"`, e.plugin+"/stripe_tap", second+"/zdemo_tap")
	if strings.Contains(page.Body.String(), foreign+"/") {
		t.Fatal("a plugin that is not first-party was offered as a choice")
	}

	rec := e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{})
	want(t, rec, 409)
	if grantedTo(t, e, e.plugin) || grantedTo(t, e, second) {
		t.Fatal("granted without a choice (order-dependent)")
	}

	rec = e.do("cashier", "POST", "/settings/tap-to-pay/choose", url.Values{"entry": {second + "/zdemo_tap"}})
	want(t, rec, 403)
	rec = e.do("manager", "POST", "/settings/tap-to-pay/choose", url.Values{"entry": {foreign + "/other_tap"}})
	want(t, rec, 400)
	if v, _, _ := e.dp.Settings.Get(context.Background(), tapChoiceSetting); v != "" {
		t.Fatalf("an ineligible choice was stored: %q", v)
	}

	rec = e.do("manager", "POST", "/settings/tap-to-pay/choose", url.Values{"entry": {second + "/zdemo_tap"}})
	want(t, rec, 200)
	var n int
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'tap_to_pay.entry_chosen'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("choice audit rows = %d (%v)", n, err)
	}
	rec = e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{})
	want(t, rec, 200)
	if !grantedTo(t, e, second) || grantedTo(t, e, e.plugin) {
		t.Fatal("the grant did not land on the chosen plugin only")
	}
}

// One eligible entry is preselected: no choice list, the grant works.
func TestTapSettings_OneEligible_NoChoiceShown(t *testing.T) {
	e := tapSettingsRig(t)
	addTapPlugin(t, e, "com.example.payment-other", "other_tap") // not first-party
	page := e.do("manager", "GET", "/settings/tap-to-pay", nil)
	want(t, page, 200)
	if strings.Contains(page.Body.String(), `data-testid="tap-choice"`) {
		t.Fatal("a choice list was shown with one eligible entry")
	}
	want(t, e.do("manager", "POST", "/settings/tap-to-pay/grant", url.Values{}), 200)
}

// The production check reads the package on disk: a release that verifies
// against the marketplace key but has no first-party publisher signature is
// refused; the same release signed by the first-party key is accepted; an
// edited package is refused.
func TestTapFirstPartyVerified_RealSignatures(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	_, dp := newPluginSettingsTestDeps(t)
	mPub, mPriv, _ := ed25519.GenerateKey(rand.Reader)
	fPub, fPriv, _ := ed25519.GenerateKey(rand.Reader)
	prevKey := buildinfo.FirstPartyPublisherKey
	buildinfo.FirstPartyPublisherKey = hex.EncodeToString(fPub)
	t.Cleanup(func() { buildinfo.FirstPartyPublisherKey = prevKey })
	setCompiledMarketplaceKey(t, "")
	dp.Cfg.Marketplace = config.MarketplaceConfig{PublicKey: hex.EncodeToString(mPub)}

	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	t.Cleanup(func() { paths.Init(prev) })

	install := func(id string, publisher ed25519.PrivateKey) string {
		dir := filepath.Join(root, "plugins", id, "1.0.0")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.wasm"), []byte("\x00asm\x01\x00\x00\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
		m := plugins.Manifest{ID: id, Name: "Pay", Version: "1.0.0", Entrypoint: "./plugin.wasm",
			Runtime: "wasm", CanonicalType: "payment", DeviceArch: "any"}
		digest, err := plugins.ComputeContentDigest(dir)
		if err != nil {
			t.Fatal(err)
		}
		m.ContentDigest = digest
		sign := func(k ed25519.PrivateKey, c plugins.Manifest) string {
			raw, _ := json.Marshal(c)
			return hex.EncodeToString(ed25519.Sign(k, raw))
		}
		content := m
		legacy := m
		legacy.ContentDigest = ""
		m.ContentSignature, m.Signature = sign(mPriv, content), sign(mPriv, legacy)
		if publisher != nil {
			m.PublisherSignature = sign(publisher, content)
		}
		raw, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES(?,'1.0.0','Pay','d','wasm','entry','url','sha','a','s','[]',0,'0.0.0','1',datetime('now'))`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := dp.Db.Exec(`INSERT INTO plugins(id,name,version,entrypoint,is_active) VALUES(?,'Pay','1.0.0','entry',1)`, id); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	ctx := context.Background()
	install(plugins.FirstPartyIDPrefix+"payment-lookalike", nil)
	if tapFirstPartyVerified(ctx, dp, plugins.FirstPartyIDPrefix+"payment-lookalike") {
		t.Fatal("a marketplace-signed look-alike under the prefix was accepted as first-party")
	}
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	install(plugins.FirstPartyIDPrefix+"payment-forged", otherPriv)
	if tapFirstPartyVerified(ctx, dp, plugins.FirstPartyIDPrefix+"payment-forged") {
		t.Fatal("a publisher signature by another key was accepted")
	}
	ours := install(plugins.FirstPartyIDPrefix+"payment-demo", fPriv)
	if !tapFirstPartyVerified(ctx, dp, plugins.FirstPartyIDPrefix+"payment-demo") {
		t.Fatal("a release signed by the first-party key was refused")
	}
	if err := os.WriteFile(filepath.Join(ours, "plugin.wasm"), []byte("\x00asm\x01\x00\x00\x00edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tapFirstPartyVerified(ctx, dp, plugins.FirstPartyIDPrefix+"payment-demo") {
		t.Fatal("an edited package was still accepted")
	}

	// Review I3: the verdict tells "verified NOT first-party" (final) from
	// "could not verify now" (a package being replaced reads as edited).
	for id, want := range map[string]firstPartyVerdict{
		plugins.FirstPartyIDPrefix + "payment-lookalike": firstPartyNo,
		plugins.FirstPartyIDPrefix + "payment-forged":    firstPartyNo,
		plugins.FirstPartyIDPrefix + "payment-demo":      firstPartyUnknown, // edited above
		plugins.FirstPartyIDPrefix + "payment-absent":    firstPartyUnknown,
		"com.example.not-ours":                           firstPartyNo,
	} {
		if got := tapFirstPartyVerdict(ctx, dp, id); got != want {
			t.Errorf("%s: verdict %v, want %v", id, got, want)
		}
	}
	install(plugins.FirstPartyIDPrefix+"payment-good", fPriv)
	if got := tapFirstPartyVerdict(ctx, dp, plugins.FirstPartyIDPrefix+"payment-good"); got != firstPartyYes {
		t.Errorf("verdict %v for a first-party release", got)
	}
}

// Review I3: a cached pass belongs to one installed build. A replaced build
// (manifest rewritten: install or update) or an uninstall is checked again.
func TestTapFirstPartyCache_ReplacedBuildIsCheckedAgain(t *testing.T) {
	_, dp := newPluginSettingsTestDeps(t)
	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	t.Cleanup(func() { paths.Init(prev) })
	id := plugins.FirstPartyIDPrefix + "cache-demo"
	dir := filepath.Join(root, "plugins", id, "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES(?,'1.0.0','C','d','wasm','entry','url','sha','a','s','[]',0,'0.0.0','1',datetime('now'))`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugins(id,name,version,entrypoint,is_active) VALUES(?,'C','1.0.0','entry',1)`, id); err != nil {
		t.Fatal(err)
	}
	checks := 0
	stubTapFirstParty(t, func(string) bool { checks++; return true })
	ctx := context.Background()
	tapFirstPartyCached(ctx, dp, id, false)
	tapFirstPartyCached(ctx, dp, id, false)
	if checks != 1 {
		t.Fatalf("checks %d, want the pass reused", checks)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(manifest, later, later); err != nil {
		t.Fatal(err)
	}
	tapFirstPartyCached(ctx, dp, id, false)
	if checks != 2 {
		t.Fatalf("checks %d: a replaced build passed on the old entry", checks)
	}
	if _, err := dp.Db.Exec(`DELETE FROM plugins WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	tapFirstPartyCached(ctx, dp, id, false)
	if checks != 3 {
		t.Fatalf("checks %d: an uninstalled plugin passed on the old entry", checks)
	}
}

// resetTapFirstPartyCache drops every cached check (test helper: no production
// caller; the cache expires by TTL).
func resetTapFirstPartyCache() {
	tapFirstPartyCache.Lock()
	tapFirstPartyCache.until = map[string]time.Time{}
	tapFirstPartyCache.build = map[string]string{}
	tapFirstPartyCache.Unlock()
}

// Review S1: the plugin_event port's single verdict path reuses a "yes" for
// the same installed build, and checks again once the build is replaced.
func TestTapFirstPartyVerdictCached_ReusesAPass(t *testing.T) {
	_, dp := newPluginSettingsTestDeps(t)
	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	t.Cleanup(func() { paths.Init(prev) })
	id := plugins.FirstPartyIDPrefix + "verdict-cache"
	dir := filepath.Join(root, "plugins", id, "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES(?,'1.0.0','C','d','wasm','entry','url','sha','a','s','[]',0,'0.0.0','1',datetime('now'))`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugins(id,name,version,entrypoint,is_active) VALUES(?,'C','1.0.0','entry',1)`, id); err != nil {
		t.Fatal(err)
	}
	calls := 0
	stubTapFirstParty(t, func(string) bool { calls++; return true })
	ctx := context.Background()
	for range 2 {
		if v := tapFirstPartyVerdictCached(ctx, dp, id); v != firstPartyYes {
			t.Fatalf("verdict %v", v)
		}
	}
	if calls != 1 {
		t.Fatalf("verdict asked %d times, want the pass reused", calls)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(manifest, later, later); err != nil {
		t.Fatal(err)
	}
	tapFirstPartyVerdictCached(ctx, dp, id)
	if calls != 2 {
		t.Fatalf("calls %d: a replaced build passed on the old entry", calls)
	}
}

// installTapBuild installs pluginID 1.0.0 with a manifest file on disk, so
// tapBuildKey names a build and the pass cache can be used.
func installTapBuild(t *testing.T, dp *common.Deps, pluginID string) {
	t.Helper()
	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	t.Cleanup(func() { paths.Init(prev) })
	dir := filepath.Join(root, "plugins", pluginID, "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES(?,'1.0.0','C','d','wasm','entry','url','sha','a','s','[]',0,'0.0.0','1',datetime('now'))`, pluginID); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugins(id,name,version,entrypoint,is_active) VALUES(?,'C','1.0.0','entry',1)`, pluginID); err != nil {
		t.Fatal(err)
	}
}

// Final review 2026-12-23: only a "yes" is cached. An "unknown" or a "no"
// is asked again on the next call, so an "unknown" (package being replaced)
// can never read as "yes" for tapFirstPartyTTL.
func TestTapFirstPartyVerdictCached_NoAndUnknownAreNotCached(t *testing.T) {
	_, dp := newPluginSettingsTestDeps(t)
	id := plugins.FirstPartyIDPrefix + "verdict-nocache"
	installTapBuild(t, dp, id)
	if tapBuildKey(context.Background(), dp, id) == "" {
		t.Fatal("no build key: the cache would not be used, the test would prove nothing")
	}
	stubTapFirstParty(t, func(string) bool { return true }) // restores the vars and clears the cache
	answers := []firstPartyVerdict{firstPartyUnknown, firstPartyNo, firstPartyYes}
	calls := 0
	tapFirstPartyVerdictFn = func(context.Context, *common.Deps, string) firstPartyVerdict {
		v := answers[min(calls, len(answers)-1)]
		calls++
		return v
	}
	for i, want := range answers {
		if got := tapFirstPartyVerdictCached(context.Background(), dp, id); got != want {
			t.Fatalf("call %d: verdict %v, want the stub's %v", i+1, got, want)
		}
	}
	if calls != len(answers) {
		t.Fatalf("stub asked %d times, want %d (a no or unknown was cached)", calls, len(answers))
	}
}
