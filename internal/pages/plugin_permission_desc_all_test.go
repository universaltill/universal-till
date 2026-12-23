package pages

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// Owner 2026-12-22: the plugin settings page showed raw names such as
// net:payment_broker with no words. Every permission core knows gets a
// plain-language line, and the line exists in English.
func TestDescribePermission_EveryKnownPermissionHasPlainWords(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("web", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	en := map[string]string{}
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	names := exactPermissionNames(t)
	if len(names) < 20 {
		t.Fatalf("allow-list looks empty: %d names", len(names))
	}
	// One sample of every shaped form isKnownPermission accepts.
	names = append(names,
		"net:api.example.com", "net:*", "tcp:printer.example.com:9100",
		"sales:read", "items:write", "storage.local.10MB",
		"view:sales", "ui:slot:reports.panels", "ai.send.sales", "ai.tools.write:catalog",
		"net:validation:crl.example.com", "net:{account}",
	)
	for _, n := range names {
		b := describePermission(n)
		if b.DescKey == "" {
			t.Errorf("permission %q has no description key", n)
			continue
		}
		if !strings.HasPrefix(b.DescKey, "plugins.permissions.desc.") {
			t.Errorf("permission %q: key %q is outside plugins.permissions.desc.", n, b.DescKey)
		}
		if strings.TrimSpace(en[b.DescKey]) == "" {
			t.Errorf("permission %q: key %q is missing in en.json", n, b.DescKey)
		}
	}
	// The wording the owner asked for.
	if got := en[describePermission(plugins.BrokerNetPermission).DescKey]; !strings.Contains(got, "card payment service") {
		t.Errorf("net:payment_broker description = %q", got)
	}
	// A setting-bound grant keeps its own wording (no generic net: line).
	if b := describePermission("net:@setting:api_url"); b.DescKey != "" || b.SettingKeys == "" {
		t.Errorf("setting-bound grant: DescKey=%q SettingKeys=%q", b.DescKey, b.SettingKeys)
	}
	// An unknown string stays undescribed.
	if b := describePermission("not a permission"); b.DescKey != "" {
		t.Errorf("unknown permission got key %q", b.DescKey)
	}
}

// exactPermissionNames reads the keys of plugins' exactPermissions map from
// its source, so a permission added there cannot ship without plain words.
// A key written as a constant is resolved below; an unknown one fails.
func exactPermissionNames(t *testing.T) []string {
	t.Helper()
	consts := map[string]string{
		"CloudRecordsPermission":     plugins.CloudRecordsPermission,
		"CustomersPickPermission":    plugins.CustomersPickPermission,
		"BrokerNetPermission":        plugins.BrokerNetPermission,
		"TapDevicePermission":        plugins.TapDevicePermission,
		"SigningDevicePermission":    plugins.SigningDevicePermission,
		"FiscalCredentialPermission": plugins.FiscalCredentialPermission,
	}
	src := filepath.Join("internal", "plugins", "permission_allowlist.go")
	f, err := parser.ParseFile(token.NewFileSet(), src, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "exactPermissions" || len(vs.Values) != 1 {
			return true
		}
		lit, ok := vs.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatalf("exactPermissions is no longer a map literal")
		}
		for _, el := range lit.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				t.Fatalf("exactPermissions: unexpected element")
			}
			switch k := kv.Key.(type) {
			case *ast.BasicLit:
				v, err := strconv.Unquote(k.Value)
				if err != nil {
					t.Fatal(err)
				}
				names = append(names, v)
			case *ast.Ident:
				v, ok := consts[k.Name]
				if !ok {
					t.Fatalf("exactPermissions key %s: add the constant to this test", k.Name)
				}
				names = append(names, v)
			default:
				t.Fatalf("exactPermissions: unexpected key form")
			}
		}
		return false
	})
	return names
}
