package plugins

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
)

// ut-docs#7838 (ADR-0226 amendment 2026-12-03): provider_permissions.

const (
	ftProvider = fiscal.ProviderFiskaltrust // core-neutral:allow provider value under test
	ftSandbox  = "possystem-api-sandbox.fiskaltrust.eu"
	ftProdHost = "possystem-api.fiskaltrust.eu"
)

func provRow(key, host string) string { return "provider:" + key + ":net:" + host }

func setShopSetting(t *testing.T, d *sql.DB, k, v string) {
	t.Helper()
	if err := data.NewSettingsRepo(d).Set(context.Background(), k, v); err != nil {
		t.Fatal(err)
	}
}

// setProviderState: a DE shop with the given provider and connection env ("" = unset).
func setProviderState(t *testing.T, d *sql.DB, provider, env string) {
	t.Helper()
	setShopSetting(t, d, data.StoreCountrySettingsKey, "DE")
	if provider != "" {
		setShopSetting(t, d, fiscal.SigningProviderKey("DE"), provider)
	}
	if env != "" {
		setShopSetting(t, d, fiscal.SigningProviderEnvKey("DE"), env)
	}
}

func provExact(t *testing.T, d *sql.DB, id, host string) bool {
	t.Helper()
	exact, wildcard, err := netGrantMatch(context.Background(), d, id, host)
	if err != nil || wildcard {
		t.Fatalf("netGrantMatch: wildcard=%v err=%v", wildcard, err)
	}
	return exact
}

// (1)-(3): the grant counts only while provider == key AND env == sandbox.
func TestProviderGrant_CountsOnlyWhileSelectedAndSandbox(t *testing.T) {
	cases := []struct {
		name, provider, env string
		want                bool
	}{
		{"fiskaltrust + sandbox", ftProvider, "sandbox", true},
		{"provider none", fiscal.ProviderNone, "sandbox", false},
		{"provider hardware_tse", fiscal.ProviderHardware, "sandbox", false},
		{"provider unset", "", "sandbox", false},
		{"env production", ftProvider, "production", false},
		{"env unset", ftProvider, "", false},
		{"env odd case", ftProvider, "Sandbox ", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := hostfnTestDB(t)
			const id = "com.test.prov"
			seedPlugin(t, d, id)
			grantPerm(t, d, id, provRow(ftProvider, ftSandbox))
			setProviderState(t, d, c.provider, c.env)
			if got := provExact(t, d, id, ftSandbox); got != c.want {
				t.Fatalf("netGrantMatch exact = %v, want %v", got, c.want)
			}
			// (6) the known-offline / Test-button view agrees with egress.
			needs, err := PluginNetworkNeeds(context.Background(), d, id)
			if err != nil {
				t.Fatal(err)
			}
			var want NetworkNeeds
			if c.want {
				want = NetworkNeeds{Any: true, Hosts: []string{ftSandbox}}
			}
			if !reflect.DeepEqual(needs, want) {
				t.Fatalf("PluginNetworkNeeds = %+v, want %+v", needs, want)
			}
		})
	}
}

func TestProviderGrant_UngrantedRowCountsForNothing(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	seedPlugin(t, d, id)
	if err := data.NewPluginRepo(d).InsertPluginPermissions(context.Background(), nil, id, []string{provRow(ftProvider, ftSandbox)}); err != nil {
		t.Fatal(err)
	}
	setProviderState(t, d, ftProvider, "sandbox")
	if provExact(t, d, id, ftSandbox) {
		t.Fatal("an ungranted provider row must not admit the host")
	}
}

// (4) and (5): another provider's rows never apply; an unknown key admits nothing.
func TestProviderGrant_OtherAndUnknownKeysAdmitNothing(t *testing.T) {
	const other = fiscal.ProviderFiskalyManaged // core-neutral:allow provider value under test
	for _, c := range []struct{ name, row, active string }{
		{"other provider's row while fiskaltrust is active", provRow(other, ftSandbox), ftProvider},
		{"fiskaltrust row while the other is active", provRow(ftProvider, ftSandbox), other},
		{"unknown key, set as the provider", provRow("bogus", ftSandbox), "bogus"},
		{"unknown key, fiskaltrust active", provRow("bogus", ftSandbox), ftProvider},
		{"empty key", provRow("", ftSandbox), ftProvider},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := hostfnTestDB(t)
			const id = "com.test.prov"
			seedPlugin(t, d, id)
			grantPerm(t, d, id, c.row)
			setProviderState(t, d, c.active, "sandbox")
			if provExact(t, d, id, ftSandbox) {
				t.Fatal("grant applied")
			}
			if n, _ := PluginNetworkNeeds(context.Background(), d, id); n.Any || len(n.Hosts) != 0 {
				t.Fatalf("needs = %+v, want none", n)
			}
		})
	}
}

// A stored row naming a production host is dead weight even with the right
// provider and env: the allow-list is re-checked at use, not only at install.
func TestProviderGrant_StoredProductionHostNeverApplies(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	seedPlugin(t, d, id)
	grantPerm(t, d, id, provRow(ftProvider, ftProdHost))
	setProviderState(t, d, ftProvider, "sandbox")
	if provExact(t, d, id, ftProdHost) {
		t.Fatal("production host admitted")
	}
}

// (8) a plain net: grant on the same host is unchanged by the new code, and a
// provider row never widens plain net: behaviour.
func TestProviderGrant_PlainNetGrantUnchanged(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	seedPlugin(t, d, id)
	grantPerm(t, d, id, "net:"+ftSandbox)
	for _, state := range [][2]string{{ftProvider, "sandbox"}, {ftProvider, "production"}, {fiscal.ProviderNone, ""}} {
		setProviderState(t, d, state[0], state[1])
		if !provExact(t, d, id, ftSandbox) {
			t.Fatalf("plain net: grant lost under %v", state)
		}
	}
	// A provider row on its own is not a net: permission: no deadline widening.
	d2 := hostfnTestDB(t)
	seedPlugin(t, d2, id)
	grantPerm(t, d2, id, provRow(ftProvider, ftSandbox))
	setProviderState(t, d2, fiscal.ProviderNone, "")
	if permitted(pluginHasNetPermission(context.Background(), d2, id)) {
		t.Fatal("provider row counted as a net: grant while its provider is not selected")
	}
	setProviderState(t, d2, ftProvider, "sandbox")
	if !permitted(pluginHasNetPermission(context.Background(), d2, id)) {
		t.Fatal("selected provider's grant should widen the event deadline like net:")
	}
}

func TestProviderGrant_DoesNotTouchTCPOrOtherHosts(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	seedPlugin(t, d, id)
	grantPerm(t, d, id, provRow(ftProvider, ftSandbox))
	setProviderState(t, d, ftProvider, "sandbox")
	if provExact(t, d, id, "evil.example.com") {
		t.Fatal("other host admitted")
	}
	if ok, _ := validationGrantMatch(context.Background(), d, id, ftSandbox); ok {
		t.Fatal("validation grant derived from a provider row")
	}
	if permitted(pluginHasTCPPermission(context.Background(), d, id)) {
		t.Fatal("tcp widened")
	}
}

// (7) validation, through BOTH ParseManifest and VerifyManifest.
func TestProviderPermissions_ManifestValidation(t *testing.T) {
	const head = `{"id":"com.test.pp","name":"t","version":"1.0.0","entrypoint":"./plugin.wasm","runtime":"wasm","canonical_type":"tax","device_arch":"any","provider_permissions":`
	ok := []string{
		`{"fiskaltrust":["net:possystem-api-sandbox.fiskaltrust.eu"]}`,
		`{"fiskaltrust":["net:POSSYSTEM-API-SANDBOX.fiskaltrust.eu."]}`,
		`{"fiskaltrust":["net:possystem-api.fiskaltrust.eu"]}`, // ADR-0226 amendment 2026-12-26 (ut-docs#8920)
		`{"fiskaltrust":["net:possystem-api-sandbox.fiskaltrust.eu","net:possystem-api.fiskaltrust.eu"]}`,
		`{}`,
	}
	bad := map[string]string{
		"other host":       `{"fiskaltrust":["net:api.example.com"]}`,
		"wildcard":         `{"fiskaltrust":["net:*"]}`,
		"tcp":              `{"fiskaltrust":["tcp:possystem-api-sandbox.fiskaltrust.eu:443"]}`,
		"ip literal":       `{"fiskaltrust":["net:93.184.216.34"]}`,
		"setting-bound":    `{"fiskaltrust":["net:@setting:url"]}`,
		"account":          `{"fiskaltrust":["net:{account}"]}`,
		"validation":       `{"fiskaltrust":["net:validation:possystem-api-sandbox.fiskaltrust.eu"]}`,
		"host with port":   `{"fiskaltrust":["net:possystem-api-sandbox.fiskaltrust.eu:8443"]}`,
		"empty host":       `{"fiskaltrust":["net:"]}`,
		"not a net grant":  `{"fiskaltrust":["storage"]}`,
		"unknown provider": `{"bogus":["net:possystem-api-sandbox.fiskaltrust.eu"]}`,
		"empty provider":   `{"":["net:possystem-api-sandbox.fiskaltrust.eu"]}`,
		"nested provider:": `{"fiskaltrust":["provider:fiskaltrust:net:possystem-api-sandbox.fiskaltrust.eu"]}`,
	}
	mv := structuralOnlyVerifier()
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "manifest.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, s := range ok {
		if _, err := ParseManifest(strings.NewReader(head + s + `}`)); err != nil {
			t.Errorf("ParseManifest %s: %v", s, err)
		}
		if _, err := mv.VerifyManifest(write(head + s + `}`)); err != nil {
			t.Errorf("VerifyManifest %s: %v", s, err)
		}
	}
	for name, s := range bad {
		if _, err := ParseManifest(strings.NewReader(head + s + `}`)); err == nil || !strings.Contains(err.Error(), "provider_permissions") {
			t.Errorf("ParseManifest %s: want a provider_permissions refusal, got %v", name, err)
		}
		if _, err := mv.VerifyManifest(write(head + s + `}`)); err == nil || !strings.Contains(err.Error(), "provider_permissions") {
			t.Errorf("VerifyManifest %s: want a provider_permissions refusal, got %v", name, err)
		}
	}
}

// A provider: string is not a manifest permission by itself: it exists only
// as the stored form of provider_permissions.
func TestProviderPermissions_NotAPlainManifestPermission(t *testing.T) {
	if isKnownPermission(provRow(ftProvider, ftSandbox)) {
		t.Fatal("provider:... accepted inside permissions[]")
	}
	if _, ok := ProviderPermissionEnv(provRow(ftProvider, ftSandbox)); !ok {
		t.Fatal("well-formed stored row not recognised")
	}
	for _, s := range []string{"net:" + ftSandbox, "provider:fiskaltrust", "provider:fiskaltrust:net:*", "provider:fiskaltrust:tcp:x:1"} {
		if _, ok := ProviderPermissionEnv(s); ok {
			t.Errorf("%q recognised as a provider row", s)
		}
	}
}

// Storage: rows follow the plugin_permissions flow (insert-only, granted
// flag, prune), and an update dropping the field prunes the row.
func TestProviderPermissions_PersistAndPrune(t *testing.T) {
	d := hostfnTestDB(t)
	ctx := context.Background()
	m := &Manifest{ID: "com.test.pp", Name: "pp", Version: "1.0.0", Entrypoint: "./test",
		Permissions:         []string{"events:receive"},
		ProviderPermissions: map[string][]string{ftProvider: {"net:" + ftSandbox}}}
	if err := PersistManifest(ctx, d, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	perms, _ := ListPluginPermissions(ctx, d, m.ID)
	got := map[string]bool{}
	for _, p := range perms {
		got[p.Name] = p.Granted
	}
	if g, ok := got[provRow(ftProvider, ftSandbox)]; !ok || g {
		t.Fatalf("rows = %v, want the provider row, ungranted until granted", got)
	}
	// Re-persist must not reset an operator's grant (insert-only).
	if err := GrantPermission(ctx, d, m.ID, provRow(ftProvider, ftSandbox)); err != nil {
		t.Fatal(err)
	}
	if err := PersistManifest(ctx, d, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	setProviderState(t, d, ftProvider, "sandbox")
	if !provExact(t, d, m.ID, ftSandbox) {
		t.Fatal("grant lost on re-persist")
	}
	// The next version drops the field: the row is pruned.
	m2 := *m
	m2.ProviderPermissions = nil
	if err := PersistManifest(ctx, d, &m2, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	perms, _ = ListPluginPermissions(ctx, d, m.ID)
	for _, p := range perms {
		if strings.HasPrefix(p.Name, "provider:") {
			t.Fatalf("row %q not pruned", p.Name)
		}
	}
	if provExact(t, d, m.ID, ftSandbox) {
		t.Fatal("pruned grant still applies")
	}
}

// Marketplace/bundled first install grants declared rows like net: today.
func TestProviderPermissions_FirstDeclarationGranted(t *testing.T) {
	d := hostfnTestDB(t)
	ctx := context.Background()
	m := &Manifest{ID: "com.test.pp", Name: "pp", Version: "1.0.0", Entrypoint: "./test",
		ProviderPermissions: map[string][]string{ftProvider: {"net:" + ftSandbox}}}
	if err := PersistManifest(ctx, d, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	GrantDeclaredPermissions(ctx, d, m, map[string]bool{}, nil)
	setProviderState(t, d, ftProvider, "sandbox")
	if !provExact(t, d, m.ID, ftSandbox) {
		t.Fatal("first declaration not granted")
	}
	// A revoke survives an update.
	if err := RevokePermission(ctx, d, m.ID, provRow(ftProvider, ftSandbox)); err != nil {
		t.Fatal(err)
	}
	GrantDeclaredPermissions(ctx, d, m, map[string]bool{provRow(ftProvider, ftSandbox): true}, nil)
	if provExact(t, d, m.ID, ftSandbox) {
		t.Fatal("revoke did not survive")
	}
}

// COMPAT (ut-docs#3288).
func TestProviderPermissions_Compat(t *testing.T) {
	// A NEW core loads an OLD manifest (no field) unchanged, and marshals it
	// without the key, so existing signatures keep verifying.
	oldDoc := `{"id":"com.test.old","name":"o","version":"1.0.0","entrypoint":"./p.wasm","runtime":"wasm","permissions":["net:api.example.com"]}`
	m, err := ParseManifest(strings.NewReader(oldDoc))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(m)
	if strings.Contains(string(raw), "provider_permissions") {
		t.Fatalf("empty field marshalled: %s", raw)
	}
	// An OLD core decodes a manifest carrying the field: Go's decoder ignores
	// unknown top-level fields (modelled with a struct that lacks it).
	newDoc := `{"id":"com.test.new","name":"n","version":"1.0.0","entrypoint":"./p.wasm","runtime":"wasm","permissions":["net:api.example.com"],"provider_permissions":{"fiskaltrust":["net:` + ftSandbox + `"]}}`
	var old struct {
		ID          string   `json:"id"`
		Permissions []string `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(newDoc), &old); err != nil || old.ID != "com.test.new" || len(old.Permissions) != 1 {
		t.Fatalf("old-shaped decode: %+v %v", old, err)
	}
	// The new core signs and verifies a manifest WITH the field end to end.
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	mv, err := NewManifestVerifier(hex.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	nm := contentTestManifest()
	nm.CanonicalType = "tax"
	nm.ProviderPermissions = map[string][]string{ftProvider: {"net:" + ftSandbox}}
	path := writeSignedPackageDir(t, nm, priv, contentTestFiles())
	if _, err := mv.VerifyManifest(path); err != nil {
		t.Fatalf("signed manifest with provider_permissions refused: %v", err)
	}
	// The signature covers the field: dropping it from the file breaks it.
	// This is also why an OLD core, which re-marshals its own struct without
	// the field, cannot verify the signature of such a manifest: the
	// marketplace must serve it only to cores that know the field (min core
	// version). Pinned here so nobody assumes otherwise.
	stripped := *nm
	stripped.ProviderPermissions = nil
	sigOver, _ := legacySignedBytes(*nm)
	sigOld, _ := legacySignedBytes(stripped)
	sig, _ := hex.DecodeString(nm.Signature)
	if !ed25519.Verify(pub, sigOver, sig) || ed25519.Verify(pub, sigOld, sig) {
		t.Fatal("signature must cover provider_permissions")
	}
}

// (9) end to end: a real wasm guest reaches the sandbox stand-in only while
// the provider is selected and the env is sandbox.
func TestProviderGrant_EndToEndEgress(t *testing.T) {
	guest := buildHostfnGuest(t)
	cert, pool := egressTestCert(t)
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	env := &egressEnv{
		dns:   map[string][]string{ftSandbox: {"93.184.216.34"}},
		route: map[string]string{"93.184.216.34": srv.Listener.Addr().String()},
	}
	const pluginID = "com.test.ppegress"
	w := NewWasmRuntime(t.TempDir())
	w.httpClient = env.client(pool)
	if err := w.load(context.Background(), pluginID, "1.0.0", guest); err != nil {
		t.Fatal(err)
	}
	w.hasNet[pluginID] = true
	url := "https://" + ftSandbox + "/x"
	for _, c := range []struct {
		name, provider, env string
		wantOK              bool
	}{
		{"selected + sandbox", ftProvider, "sandbox", true},
		{"none selected", fiscal.ProviderNone, "sandbox", false},
		{"production env", ftProvider, "production", false},
		{"env unset", ftProvider, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := hostfnTestDB(t)
			seedPlugin(t, d, pluginID)
			grantPerm(t, d, pluginID, "storage")
			grantPerm(t, d, pluginID, provRow(ftProvider, ftSandbox))
			setProviderState(t, d, c.provider, c.env)
			before := hits.Load()
			res := runGuest(t, w, d, pluginID, url)
			if c.wantOK {
				if res["http_status"] != float64(200) {
					t.Fatalf("status %v code %v, want 200", res["http_status"], res["http_code"])
				}
				return
			}
			if res["http_code"] != float64(hostErrDenied) {
				t.Fatalf("code %v status %v, want denied", res["http_code"], res["http_status"])
			}
			if hits.Load() != before {
				t.Fatal("refused request reached the stand-in")
			}
		})
	}
}

// A host named under provider_permissions must not also be a plain net:
// permission: the plain grant is unconditional and would silently defeat the
// provider scoping (Tester/Reviewer finding, ut-docs#7838).
func TestProviderPermissions_HostAlsoOnPlainListRefused(t *testing.T) {
	const head = `{"id":"com.test.pp","name":"t","version":"1.0.0","entrypoint":"./plugin.wasm","runtime":"wasm","canonical_type":"tax","device_arch":"any","provider_permissions":{"fiskaltrust":["net:possystem-api-sandbox.fiskaltrust.eu"]},"permissions":`
	for _, plain := range []string{
		`["net:possystem-api-sandbox.fiskaltrust.eu"]`,
		`["storage","net:POSSYSTEM-API-SANDBOX.fiskaltrust.eu."]`,
	} {
		_, err := ParseManifest(strings.NewReader(head + plain + `}`))
		if err == nil || !strings.Contains(err.Error(), "provider_permissions") {
			t.Errorf("ParseManifest permissions=%s: want a provider_permissions refusal, got %v", plain, err)
		}
	}
	// Another plain host next to the provider grant stays fine.
	if _, err := ParseManifest(strings.NewReader(head + `["net:api.example.com"]}`)); err != nil {
		t.Errorf("unrelated plain host refused: %v", err)
	}
}

// ut-docs#8920 (ADR-0226 amendment 2026-12-26): the production host counts only
// for fiskaltrust, in environment production, with the shop's switch on, and
// for a shop known not to be a test shop. Each host belongs to one
// environment: never both at once.
func TestProviderGrant_ProductionHost(t *testing.T) {
	for name, c := range map[string]struct {
		country, provider, env, sw, test string
		prod, sandbox                    bool
	}{
		"live shop":                  {"DE", ftProvider, "production", "true", "false", true, false},
		"sandbox, switch on":         {"DE", ftProvider, "sandbox", "true", "false", false, true},
		"sandbox, switch off":        {"DE", ftProvider, "sandbox", "false", "true", false, true},
		"switch off":                 {"DE", ftProvider, "production", "false", "false", false, false},
		"switch never received":      {"DE", ftProvider, "production", "", "false", false, false},
		"test shop":                  {"DE", ftProvider, "production", "true", "true", false, false},
		"test shop is unknown":       {"DE", ftProvider, "production", "true", "", false, false},
		"no environment":             {"DE", ftProvider, "", "true", "false", false, false},
		"other environment":          {"DE", ftProvider, "Production", "true", "false", false, false},
		"no provider":                {"DE", fiscal.ProviderNone, "production", "true", "false", false, false},
		"card":                       {"DE", fiscal.ProviderHardware, "production", "true", "false", false, false},
		"country without the switch": {"TR", ftProvider, "production", "true", "false", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := hostfnTestDB(t)
			const id = "com.test.prov"
			seedPlugin(t, d, id)
			grantPerm(t, d, id, provRow(ftProvider, ftSandbox))
			grantPerm(t, d, id, provRow(ftProvider, ftProdHost))
			setShopSetting(t, d, data.StoreCountrySettingsKey, c.country)
			for k, v := range map[string]string{
				fiscal.SigningProviderKey(c.country): c.provider, fiscal.SigningProviderEnvKey(c.country): c.env,
				"entitlement.de_fiscal_production": c.sw, "entitlement.test_shop": c.test,
			} {
				if v != "" {
					setShopSetting(t, d, k, v)
				}
			}
			if got := provExact(t, d, id, ftProdHost); got != c.prod {
				t.Errorf("production host %v, want %v", got, c.prod)
			}
			if got := provExact(t, d, id, ftSandbox); got != c.sandbox {
				t.Errorf("sandbox host %v, want %v", got, c.sandbox)
			}
		})
	}
}

// The switch works at the next call, without a restart.
func TestProviderGrant_ProductionHostClosesAtOnce(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.prov"
	seedPlugin(t, d, id)
	grantPerm(t, d, id, provRow(ftProvider, ftProdHost))
	setProviderState(t, d, ftProvider, "production")
	setShopSetting(t, d, "entitlement.de_fiscal_production", "true")
	setShopSetting(t, d, "entitlement.test_shop", "false")
	if !provExact(t, d, id, ftProdHost) {
		t.Fatal("closed for a live shop")
	}
	setShopSetting(t, d, "entitlement.de_fiscal_production", "false")
	if provExact(t, d, id, ftProdHost) {
		t.Fatal("still open after the switch went off")
	}
}

// A manifest may name the production host for fiskaltrust only, and never as a
// plain permission.
func TestProviderPermissions_ProductionHostInAManifest(t *testing.T) {
	m := &Manifest{ProviderPermissions: map[string][]string{ftProvider: {"net:" + ftSandbox, "net:" + ftProdHost}}}
	if err := validateProviderPermissions(m); err != nil {
		t.Errorf("both hosts: %v", err)
	}
	m.Permissions = []string{"net:" + ftProdHost}
	if validateProviderPermissions(m) == nil {
		t.Error("the production host as a plain permission was accepted")
	}
	for key, host := range map[string]string{"bogus": ftProdHost, ftProvider: "possystem-api.example.eu"} {
		if validateProviderPermissions(&Manifest{ProviderPermissions: map[string][]string{key: {"net:" + host}}}) == nil {
			t.Errorf("%s %s accepted", key, host)
		}
	}
}

// ut-docs#8977: the export files come from the provider's cash register host,
// one per environment like the signing hosts.
func TestProviderHosts_ExportFiles(t *testing.T) {
	for env, host := range map[string]string{fiscal.CloudEnvSandbox: "cloudcashbox-sandbox.fiskaltrust.de", fiscal.CloudEnvProduction: "cloudcashbox.fiskaltrust.de"} {
		if got, ok := providerHostEnv(fiscal.ProviderFiskaltrust, host); !ok || got != env {
			t.Errorf("%s: %q, %v, want %s", host, got, ok, env)
		}
	}
}
