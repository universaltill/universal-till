package pages

import (
	"context"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0280 §3.3/§3.7: the feed's report plugins are installed on the main
// till only (an additional till gets them through the plugin sync), and the
// feed can install nothing but the report plugin it named.
func TestReportPluginHost_MainTillOnly(t *testing.T) {
	_, d := newSyncSalesTestDeps(t)
	ctx := context.Background()
	h := reportPluginHost{d: d}
	if !h.AutoInstallAllowed(ctx) {
		t.Fatal("main till: allowed")
	}
	if err := d.Settings.Set(ctx, "sync.primary_url", "https://main.local"); err != nil {
		t.Fatal(err)
	}
	if h.AutoInstallAllowed(ctx) {
		t.Fatal("an additional till never installs from the feed")
	}
}

func TestReportPluginHost_OnlyTheNamedReportPlugin(t *testing.T) {
	check := reportPluginPreInstall("com.universaltill.report.a")
	ok := &plugins.Manifest{ID: "com.universaltill.report.a", CanonicalType: "report", Runtime: "none"}
	if err := check(context.Background(), ok, ""); err != nil {
		t.Fatalf("the named report plugin: %v", err)
	}
	for name, m := range map[string]*plugins.Manifest{
		"other id":   {ID: "com.universaltill.report.b", CanonicalType: "report", Runtime: "none"},
		"not report": {ID: "com.universaltill.report.a", CanonicalType: "payment", Runtime: "wasm"},
	} {
		if err := check(context.Background(), m, ""); !errors.Is(err, errNotFeedReportPlugin) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
