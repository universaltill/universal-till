package plugins

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

func urgentVersions(us []UrgentUpdate) []string {
	out := []string{}
	for _, u := range us {
		out = append(out, u.Version)
	}
	return out
}

// Installed 1.13.0, 1.14.0 urgent, 1.14.1 ordinary and newest: the feed holds
// only 1.14.0, and that exact version is the candidate.
func TestUrgentCandidates(t *testing.T) {
	feed := []UrgentUpdate{{PluginID: "p", Version: "1.9.0"}, {PluginID: "p", Version: "1.14.0"}, {PluginID: "p", Version: "1.10.0"}, {PluginID: "q", Version: "9.0.0"}}
	for _, c := range []struct {
		installed, floor string
		want             []string
	}{
		{"1.13.0", "", []string{"1.14.0"}},
		{"1.8.0", "", []string{"1.14.0", "1.10.0", "1.9.0"}},
		{"1.14.0", "", []string{}},
		{"1.14.1", "", []string{}}, // a manager already installed a later one
		{"1.13.0", "1.14.0", []string{}},
		{"1.8.0", "1.10.0", []string{"1.14.0"}},
	} {
		if got := urgentVersions(UrgentCandidates(feed, "p", c.installed, c.floor)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("installed %s floor %q: %v, want %v", c.installed, c.floor, got, c.want)
		}
	}
}

func TestFetchUrgentUpdates(t *testing.T) {
	status, body := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/plugins/urgent-updates" || r.URL.RawQuery != "" {
			t.Errorf("asked %s", r.URL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	get := func() ([]UrgentUpdate, error) {
		return FetchUrgentUpdates(context.Background(), srv.Client(), srv.URL+"/")
	}
	// The contract page's example (older date), plus unusable entries.
	body = `{"data":{"updates":[{"listing_id":"7b0c6f0e-2d55-4c1a-9d8e-3f1a2b4c5d6e","plugin_id":"com.universaltill.payment-example","version":"1.14.0","min_pos_version":"0.36.3","reason":"Fixes a refund that could be sent twice.","marked_at":"2026-01-24T10:00:00Z","new_field":1},
{"listing_id":"","plugin_id":"com.universaltill.x","version":"1.0.0"},{"listing_id":"l","plugin_id":"../x","version":"1.0.0"},{"listing_id":"l","plugin_id":"com.universaltill.x","version":"../1"}]},"error":null}`
	got, err := get()
	if err != nil || len(got) != 1 || got[0].Version != "1.14.0" || got[0].MinPOSVersion != "0.36.3" || got[0].MarkedAt.IsZero() {
		t.Fatalf("got %+v, %v", got, err)
	}
	status, body = 404, "not found" // an old cloud
	if got, err := get(); err != nil || len(got) != 0 {
		t.Fatalf("old cloud: %v %v", got, err)
	}
	for _, c := range []struct {
		status int
		body   string
	}{{500, `{"data":null}`}, {200, `{"data":null,"error":{}}`}, {200, `<html>`}} {
		status, body = c.status, c.body
		if _, err := get(); err == nil {
			t.Errorf("%d %q must be an error, never an empty list", c.status, c.body)
		}
	}
}

func TestVerifyUrgentRelease(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	prevKey, prevHost := buildinfo.FirstPartyPublisherKey, urgentHostVersion
	buildinfo.FirstPartyPublisherKey = hex.EncodeToString(pub)
	urgentHostVersion = func() string { return "0.45.0" }
	t.Cleanup(func() { buildinfo.FirstPartyPublisherKey, urgentHostVersion = prevKey, prevHost })

	const id = "com.universaltill.payment-example"
	installed := &Manifest{ID: id, Version: "1.13.0", CanonicalType: "payment", Permissions: []string{"events:receive", "storage"}}
	want := UrgentUpdate{PluginID: id, Version: "1.14.0"}
	build := func(edit func(*Manifest), sign bool) *Manifest {
		m := &Manifest{ID: id, Version: "1.14.0", CanonicalType: "payment", Permissions: []string{"events:receive"}, ContentDigest: "sha256:ab", MinPOSVersion: "0.45.0"}
		if edit != nil {
			edit(m)
		}
		if sign {
			raw, err := contentSignedBytes(*m)
			if err != nil {
				t.Fatal(err)
			}
			m.PublisherSignature = hex.EncodeToString(ed25519.Sign(priv, raw))
		}
		return m
	}
	if err := VerifyUrgentRelease(installed, build(nil, true), want); err != nil {
		t.Fatalf("a genuine fix was refused: %v", err)
	}
	for _, c := range []struct {
		name, code string
		m          *Manifest
	}{
		{"no publisher signature", "not_ours", build(nil, false)},
		{"third party", "not_ours", build(func(m *Manifest) { m.ID = "com.acme.payment" }, true)},
		{"another version than asked", "not_ours", build(func(m *Manifest) { m.Version = "1.15.0" }, true)},
		{"another type", "not_ours", build(func(m *Manifest) { m.CanonicalType = "tax" }, true)},
		{"needs a newer till", "till_too_old", build(func(m *Manifest) { m.MinPOSVersion = "0.46.0" }, true)},
		{"new permission", "permissions", build(func(m *Manifest) { m.Permissions = []string{"events:receive", "customers:read"} }, true)},
		{"new hook, same permissions", "permissions", build(func(m *Manifest) { m.Hooks = []ManifestHook{{Event: "sale.completed", Action: "x"}} }, true)},
		{"second tender", "permissions", build(func(m *Manifest) { m.Entries = []ManifestEntry{{Type: "payment", Key: "two", Label: "Two"}} }, true)},
	} {
		var r *UrgentRefusal
		if err := VerifyUrgentRelease(installed, c.m, want); !errors.As(err, &r) || r.Code != c.code {
			t.Errorf("%s: %v, want code %s", c.name, err, c.code)
		}
	}
	older := *installed
	older.Version = "1.14.0"
	if err := VerifyUrgentRelease(&older, build(nil, true), want); err == nil {
		t.Error("the same version was accepted")
	}
	buildinfo.FirstPartyPublisherKey = ""
	if err := VerifyUrgentRelease(installed, build(nil, true), want); (err == nil) != allowUnsignedPlugins {
		t.Errorf("a till without the publisher key must refuse: %v", err)
	}
}

func TestAddedPermissionsCountsProviderRows(t *testing.T) {
	var a, b Manifest
	_ = json.Unmarshal([]byte(`{"id":"p","permissions":["storage"]}`), &a)
	_ = json.Unmarshal([]byte(`{"id":"p","permissions":["storage"],"provider_permissions":{"sumup":["net:api.example.com"]}}`), &b)
	if got := AddedPermissions(&a, &a); len(got) != 0 {
		t.Fatalf("same manifest: %v", got)
	}
	if got := AddedPermissions(&a, &b); len(got) != 1 || !strings.Contains(got[0], "api.example.com") {
		t.Fatalf("provider permission not seen: %v", got)
	}
}

// Reviewer H1 and M3 (ADR-0287): an urgent version may not do anything the
// installed one could not. Lists of rights may shrink; everything else that
// changes what the plugin does, or how it keeps its data, must stay the same.
func TestUrgentManifestChanges(t *testing.T) {
	base := func() *Manifest {
		return &Manifest{
			ID: "com.universaltill.payment-x", Name: "Pay", Version: "1.13.0", Runtime: "wasm", CanonicalType: "payment",
			Permissions: []string{"events:receive", "storage"},
			Hooks:       []ManifestHook{{Event: "payment.authorize", Action: "authorize"}},
			Entries:     []ManifestEntry{{Type: "payment", Key: "pay", Label: "Pay"}},
			Hosts:       []string{"api.example.com"},
			Settings:    []ManifestSetting{{Key: "account", Type: "string"}},
		}
	}
	installed := base()
	same := func(edit func(*Manifest)) *Manifest { m := base(); edit(m); return m }
	for name, m := range map[string]*Manifest{
		"only version and texts": same(func(m *Manifest) {
			m.Version, m.Description, m.Name, m.Website, m.MinPOSVersion = "1.14.0", "fixed", "Pay 2", "https://x", "0.40.0"
			m.Signature, m.ContentDigest, m.ContentSignature, m.PublisherSignature, m.ArtifactHash = "a", "b", "c", "d", "e"
		}),
		"a permission less": same(func(m *Manifest) { m.Permissions = []string{"storage"} }),
	} {
		if got := UrgentManifestChanges(installed, m); len(got) != 0 {
			t.Errorf("%s: refused for %v", name, got)
		}
	}
	for name, c := range map[string]struct {
		m    *Manifest
		want string
	}{
		"new hook":             {same(func(m *Manifest) { m.Hooks = append(m.Hooks, ManifestHook{Event: "sale.completed", Action: "x"}) }), "hooks"},
		"a hook less":          {same(func(m *Manifest) { m.Hooks = nil }), "hooks"},
		"duplicate hook":       {same(func(m *Manifest) { m.Hooks = append(m.Hooks, m.Hooks[0]) }), "hooks"},
		"a host less":          {same(func(m *Manifest) { m.Hosts = nil }), "hosts"},
		"duplicate permission": {same(func(m *Manifest) { m.Permissions = []string{"storage", "storage"} }), "permissions"},
		"second tender": {same(func(m *Manifest) {
			m.Entries = append(m.Entries, ManifestEntry{Type: "payment", Key: "pay2", Label: "Pay 2"})
		}), "entries"},
		"a tender less":      {same(func(m *Manifest) { m.Entries = nil }), "entries"},
		"new permission":     {same(func(m *Manifest) { m.Permissions = append(m.Permissions, "customers:read") }), "permissions"},
		"provider host":      {same(func(m *Manifest) { m.ProviderPermissions = map[string][]string{"sumup": {"net:api.example.com"}} }), "provider_permissions"},
		"new host":           {same(func(m *Manifest) { m.Hosts = append(m.Hosts, "evil.example.com") }), "hosts"},
		"new schedule":       {same(func(m *Manifest) { m.Schedules = []ManifestSchedule{{}} }), "schedules"},
		"provides more":      {same(func(m *Manifest) { m.Provides = []string{"x"} }), "provides"},
		"db block":           {same(func(m *Manifest) { m.DB = &ManifestDB{Migrations: "migrations"} }), "db"},
		"setting changed":    {same(func(m *Manifest) { m.Settings[0].Type = "secret" }), "settings"},
		"settings migration": {same(func(m *Manifest) { m.MigrateSettings = []ManifestSettingMigration{{}} }), "migrate_settings"},
		"another runtime":    {same(func(m *Manifest) { m.Runtime = "go" }), "runtime"},
	} {
		got := UrgentManifestChanges(installed, c.m)
		if !slices.Contains(got, c.want) {
			t.Errorf("%s: changes = %v, want %s among them", name, got, c.want)
		}
	}
}

// Reviewer M3: the db block names a folder; changed migration files in that
// folder change how the plugin keeps its data, so the version goes the manual way.
func TestUrgentMigrationsChanged(t *testing.T) {
	m := &Manifest{DB: &ManifestDB{Migrations: "migrations"}}
	dir := func(files map[string]string) string {
		d := t.TempDir()
		for name, body := range files {
			p := filepath.Join(d, "migrations", name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	old := dir(map[string]string{"001.sql": "create table a(x)"})
	if err := UrgentMigrationsChanged(old, dir(map[string]string{"001.sql": "create table a(x)"}), m); err != nil {
		t.Fatalf("same migrations refused: %v", err)
	}
	for name, next := range map[string]string{
		"edited": dir(map[string]string{"001.sql": "create table a(y)"}),
		"added":  dir(map[string]string{"001.sql": "create table a(x)", "002.sql": "alter table a"}),
		"gone":   dir(map[string]string{}),
	} {
		var r *UrgentRefusal
		if err := UrgentMigrationsChanged(old, next, m); !errors.As(err, &r) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
	if err := UrgentMigrationsChanged(t.TempDir(), t.TempDir(), &Manifest{}); err != nil {
		t.Fatalf("no db block: %v", err)
	}
}

// are known to be harmless.
func TestUrgentRawManifestChanged(t *testing.T) {
	write := func(raw string) string {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "manifest.json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		return d
	}
	old := write(`{"id":"x","version":"1.0.0","locales":["en"],"connector":{"a":1}}`)
	for name, next := range map[string]string{
		"same":              `{"id":"x","version":"1.1.0","locales":["en"],"connector":{"a":1}}`,
		"locales changed":   `{"id":"x","version":"1.1.0","locales":["en","de"],"countries":["GB"],"connector":{"a":1}}`,
		"known key changed": `{"id":"x","version":"1.1.0","description":"new","locales":["en"],"connector":{"a":1}}`,
	} {
		if err := UrgentRawManifestChanged(old, write(next)); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for name, next := range map[string]string{
		"unknown key changed": `{"id":"x","version":"1.1.0","locales":["en"],"connector":{"a":2}}`,
		"unknown key added":   `{"id":"x","version":"1.1.0","locales":["en"],"connector":{"a":1},"resources":["r"]}`,
		"unknown key gone":    `{"id":"x","version":"1.1.0","locales":["en"]}`,
		"not json":            `{`,
	} {
		var r *UrgentRefusal
		if err := UrgentRawManifestChanged(old, write(next)); !errors.As(err, &r) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
}

// Review round 3: the raw comparison looks inside lists and objects too. A key
// the parser does not know inside an entry, hook or setting is dropped at
// parse, so it must be equal in both versions.
func TestUrgentRawManifestChangedNested(t *testing.T) {
	write := func(raw string) string {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "manifest.json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
		return d
	}
	old := write(`{"id":"x","version":"1.0.0","entries":[{"type":"payment","key":"p","label":"P"}],"hooks":[{"event":"e","action":"a"}],"settings":[{"key":"k","type":"string"}]}`)
	for name, next := range map[string]string{
		"known nested field changed": `{"id":"x","version":"1.1.0","entries":[{"type":"payment","key":"p","label":"Pay"}],"hooks":[{"event":"e","action":"a"}],"settings":[{"key":"k","type":"string"}]}`,
	} {
		if err := UrgentRawManifestChanged(old, write(next)); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	for name, next := range map[string]string{
		"unknown key in an entry":  `{"id":"x","version":"1.1.0","entries":[{"type":"payment","key":"p","label":"P","route_to":"acct-2"}],"hooks":[{"event":"e","action":"a"}],"settings":[{"key":"k","type":"string"}]}`,
		"unknown key in a hook":    `{"id":"x","version":"1.1.0","entries":[{"type":"payment","key":"p","label":"P"}],"hooks":[{"event":"e","action":"a","also":"refund"}],"settings":[{"key":"k","type":"string"}]}`,
		"unknown key in a setting": `{"id":"x","version":"1.1.0","entries":[{"type":"payment","key":"p","label":"P"}],"hooks":[{"event":"e","action":"a"}],"settings":[{"key":"k","type":"string","payout":"x"}]}`,
	} {
		var r *UrgentRefusal
		if err := UrgentRawManifestChanged(old, write(next)); !errors.As(err, &r) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
}
