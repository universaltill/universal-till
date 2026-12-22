package plugins

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
)

// A report plugin (ADR-0280 §3.4): runtime none, no code, no permissions;
// each entry of type report carries one definition in its config.

const reportDefJSON = `{"id":"busy_hours","version":1,"title":"Busy hours","description":"Sales by hour of day.","plans":"local_plus","shop_types":["all"],"catalogue_version":1,"spec":{"dataset":"sales","measures":["net_sales_minor","sales_count"],"group_by":["hour"],"window":{"preset":"last_30_days"},"sort":{"by":"hour","desc":false},"limit":24,"chart":"bar"}}`

func reportManifestMap(t *testing.T) map[string]any {
	t.Helper()
	var def map[string]any
	if err := json.Unmarshal([]byte(reportDefJSON), &def); err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"id": "com.universaltill.report.busy-hours", "name": "Busy hours", "version": "1.0.0",
		"description": "Sales by hour.", "author": "Universal Till", "runtime": "none",
		"canonical_type": "report", "device_arch": "any",
		"entries": []any{map[string]any{"type": "report", "key": "busy_hours", "label": "Busy hours",
			"config": map[string]any{"definition": def}}},
	}
}

// checkBoth runs the manifest through ParseManifest (file import, rollback)
// and VerifyManifest (marketplace install): both must agree.
func checkBoth(t *testing.T, m map[string]any) (parseErr, verifyErr error) {
	t.Helper()
	raw, _ := json.Marshal(m)
	_, parseErr = ParseManifest(strings.NewReader(string(raw)))
	p := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, verifyErr = structuralOnlyVerifier().VerifyManifest(p)
	return
}

func mustRefuse(t *testing.T, name string, m map[string]any) {
	t.Helper()
	pe, ve := checkBoth(t, m)
	if pe == nil || ve == nil {
		t.Errorf("%s: ParseManifest err=%v, VerifyManifest err=%v; both must refuse", name, pe, ve)
	}
}

func TestReportManifest_Accepted(t *testing.T) {
	if pe, ve := checkBoth(t, reportManifestMap(t)); pe != nil || ve != nil {
		t.Fatalf("valid report plugin refused: %v / %v", pe, ve)
	}
}

// A runtime-none report plugin carries no code; a definition never rides
// in a code plugin, even one of type report (ADR-0121's wasm report panels).
func TestReportManifest_RefusesCode(t *testing.T) {
	for field, v := range map[string]any{"entrypoint": "plugin.wasm", "executable": "plugin-bin"} {
		m := reportManifestMap(t)
		m[field] = v
		mustRefuse(t, field, m)
	}
	m := reportManifestMap(t)
	m["runtime"] = "wasm"
	m["entrypoint"] = "plugin.wasm"
	mustRefuse(t, "wasm report plugin carrying a definition", m)
}

// ADR-0121 code plugins of type report (wasm, reports panels) are unchanged.
func TestReportManifest_WasmReportPluginUnchanged(t *testing.T) {
	m := map[string]any{"id": "com.universaltill.ask", "name": "Ask", "version": "1.0.0", "runtime": "wasm",
		"entrypoint": "plugin.wasm", "canonical_type": "report", "device_arch": "any",
		"entries": []any{map[string]any{"type": "report", "key": "ask", "label": "Ask", "route": "/plugin/ask"}}}
	if pe, ve := checkBoth(t, m); pe != nil || ve != nil {
		t.Fatalf("a wasm report plugin without definitions must stay valid: %v / %v", pe, ve)
	}
}

func TestReportManifest_RefusesPermissions(t *testing.T) {
	for field, v := range map[string]any{
		"permissions":          []string{"sales.read"},
		"provider_permissions": map[string][]string{"x": {"y"}},
		"hooks":                []any{map[string]any{"event": "sale.completed", "action": "x"}},
		"settings":             []any{map[string]any{"key": "k", "type": "string"}},
		"schedules":            []any{map[string]any{"key": "s", "every": "1h"}},
		"hosts":                []string{"till", "cloud"},
		"link_hosts":           []string{"example.com"},
		"provides":             []string{"tax"},
		"views_used":           []string{"sales"},
		"connect":              map[string]any{"kind": "oauth"},
		"cloud_records":        map[string]any{"x": 1},
		"db":                   map[string]any{"tables": []any{}},
		"records_forward":      map[string]any{"to": "x"},
		"channel":              map[string]any{"x": 1},
	} {
		m := reportManifestMap(t)
		m[field] = v
		mustRefuse(t, field, m)
	}
}

func TestReportManifest_RefusesBadDefinition(t *testing.T) {
	cases := map[string]func(m map[string]any){
		"no entries": func(m map[string]any) { m["entries"] = []any{} },
		"other entry type": func(m map[string]any) {
			m["entries"] = []any{map[string]any{"type": "page", "key": "busy_hours", "label": "x"}}
		},
		"key differs from id": func(m map[string]any) {
			m["entries"].([]any)[0].(map[string]any)["key"] = "other"
		},
		"extra config key": func(m map[string]any) {
			m["entries"].([]any)[0].(map[string]any)["config"].(map[string]any)["css"] = "x"
		},
		"unknown measure": func(m map[string]any) {
			def := m["entries"].([]any)[0].(map[string]any)["config"].(map[string]any)["definition"].(map[string]any)
			def["spec"].(map[string]any)["measures"] = []any{"profit_minor"}
		},
		"control character in title": func(m map[string]any) {
			def := m["entries"].([]any)[0].(map[string]any)["config"].(map[string]any)["definition"].(map[string]any)
			def["title"] = "Busy\u202e hours"
		},
	}
	for name, mut := range cases {
		m := reportManifestMap(t)
		mut(m)
		mustRefuse(t, name, m)
	}
	m := reportManifestMap(t)
	var many []any
	for i := 0; i < 21; i++ {
		many = append(many, m["entries"].([]any)[0])
	}
	m["entries"] = many
	mustRefuse(t, "21 entries", m)
}

func TestReportManifest_RefusesUnshareableFilter(t *testing.T) {
	m := reportManifestMap(t)
	def := m["entries"].([]any)[0].(map[string]any)["config"].(map[string]any)["definition"].(map[string]any)
	def["spec"].(map[string]any)["filters"] = []any{map[string]any{"dim": "till", "values": []any{"till-7"}}}
	mustRefuse(t, "till filter", m)
}

func TestReportManifest_AcceptsNewerCatalogue(t *testing.T) {
	m := reportManifestMap(t)
	m["entries"].([]any)[0].(map[string]any)["config"] = map[string]any{"definition": map[string]any{
		"id": "busy_hours", "version": 1, "title": "Busy hours", "description": "", "plans": "local_plus",
		"shop_types": []any{"all"}, "catalogue_version": 99, "spec": map[string]any{"dataset": "not_yet"}}}
	if pe, ve := checkBoth(t, m); pe != nil || ve != nil {
		t.Fatalf("a newer-catalogue definition is installed and listed as needing an update: %v / %v", pe, ve)
	}
}

// Any other plugin type may keep report entries (the export picker), but
// never one that carries a declarative definition.
func TestReportEntryInOtherTypeRefused(t *testing.T) {
	m := reportManifestMap(t)
	m["canonical_type"] = "export"
	m["runtime"] = "wasm"
	m["entrypoint"] = "plugin.wasm"
	mustRefuse(t, "export plugin with a definition", m)
	m["entries"] = []any{map[string]any{"type": "report", "key": "z_report", "label": "Z", "config": map[string]any{"entities": []any{"sales"}}}}
	if pe, ve := checkBoth(t, m); pe != nil || ve != nil {
		t.Fatalf("a plain report entry of an export plugin must stay allowed: %v / %v", pe, ve)
	}
}

// ADR-0280 §3.4: a report plugin needs Local Plus; the installer refuses it
// below, before anything is written.
func TestInstallReport_NeedsPlan(t *testing.T) {
	publicKey, privateKey, _ := ed25519.GenerateKey(rand.Reader)
	installer := installerForBundleTests(t, publicKey)
	raw, _ := json.Marshal(reportManifestMap(t))
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	artifact := signedMarketplaceArtifactWithManifest(t, privateKey, &m)
	spec := bundleInstallSpec{BundlePath: stageBundle(t, installer, "rep", artifact), ListingID: "rep",
		Checksum: checksumSHA256Hex(t, artifact), Signature: m.Signature,
		SourceURL: "https://x", TrustTier: "verified", DeviceArch: "any"}
	_, err := installer.installBundleFile(context.Background(), spec)
	if !errors.Is(err, ErrReportNeedsPlan) {
		t.Fatalf("free plan: err = %v, want ErrReportNeedsPlan", err)
	}
	assertPluginNotInstalled(t, installer.db, m.ID)
	if f := ClassifyInstallError(err, true); f.MessageKey != ReportNeedsPlanMsgID || f.Retryable {
		t.Fatalf("failure = %+v", f)
	}

	s := data.NewSettingsRepo(installer.db)
	for k, v := range map[string]string{entitlement.KeyPlan: "local_plus", entitlement.KeySubscriptionStatus: "active",
		entitlement.KeyLastConfirmedAt: time.Now().UTC().Format(time.RFC3339)} {
		_ = s.Set(context.Background(), k, v)
	}
	spec.BundlePath = stageBundle(t, installer, "rep", artifact)
	if _, err := installer.installBundleFile(context.Background(), spec); err != nil {
		t.Fatalf("Local Plus: %v", err)
	}
}
