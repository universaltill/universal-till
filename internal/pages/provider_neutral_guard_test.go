package pages

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Owner rule (2026-12-15): adding a payment plugin needs ZERO change in till
// core. The generic extension code (payment_connect, the payments.providers
// slot, approve, refresh, the connect broker client) must therefore never name
// a provider: everything provider-specific comes from the calling plugin's
// manifest and its own settings namespace.
//
// This guard lists exactly the files of those generic paths. The older
// provider-specific seams that still exist in core are NOT scanned here; they
// are listed as follow-ups in notes/ (see the build notes of this change).
func TestGenericProviderPathsNameNoProvider(t *testing.T) {
	chdirRoot(t)
	files := []string{
		"internal/plugins/wasm_paybroker_connect.go",
		"internal/plugins/legacy_key.go",
		"internal/plugins/manifest_link_hosts.go",
		"internal/data/plugin_legacy_setting.go",
		"internal/paybroker/credential.go",
		"internal/paybroker/paybroker.go",
		"internal/paybroker/caller.go",
		"internal/pages/provider_credential.go",
		"internal/pages/card_readers_page.go",
		"internal/paybroker/apptill.go",
		"internal/pages/provider_connect.go",
		"internal/pages/plugin_view_approve.go",
		"internal/pages/plugin_slot.go",
		"internal/pluginview/render.go",
		"internal/pluginview/pluginview.go",
		"internal/plugins/manifest_abi3.go",
		"sdk/plugin/hostfns.go",
		"web/ui/pages/card_readers.html",
		"web/ui/partials/pluginview/slot.html",
		"web/ui/partials/pluginview/document.html",
		"web/ui/partials/pluginview/controls.html",
	}
	re := regexp.MustCompile(`(?i)stripe|sumup|teya|viva|dojo|square|shopify|paytr|iyzico`)
	for _, f := range files {
		b, err := os.ReadFile(filepath.FromSlash(f))
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for i, line := range strings.Split(string(b), "\n") {
			if re.MatchString(line) {
				t.Errorf("%s:%d names a provider: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// Owner ruling 2026-12-16 (hardest rule): third-party provider code in till
// core is a very big mistake, and "list it for later" is not acceptable. The
// whole core (every non-test Go file, the templates, the English locale and
// its metadata, the shipped JS/CSS and the English user manual) names no
// payment provider: provider labels, capabilities and wording come from the
// plugin's manifest and its own locale bundle. Test files and test fixtures
// (testdata/) may name a provider; nothing a till runs or shows may.
//
// One reviewed exception, not payment code: the catalogue import copy names
// the CSV dialects catimport recognises (ADR-0164 §1, grandfathered; pinned
// by TestImportHelpCopy_NamesEveryAutoDetectedFormat), always next to
// "Loyverse". A line naming Loyverse is that list.
var importDialectLine = regexp.MustCompile(`Loyverse`)

func TestCoreNamesNoPaymentProvider(t *testing.T) {
	chdirRoot(t)
	re := regexp.MustCompile(`(?i)stripe|sumup|teya`)
	skipDir := map[string]bool{"testdata": true, "vendor": true, "node_modules": true}
	scan := func(root string, want func(path string) bool) {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if skipDir[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if !want(p) {
				return nil
			}
			if re.MatchString(filepath.Base(p)) {
				t.Errorf("%s: the file name names a provider", filepath.ToSlash(p))
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Errorf("%s: %v", p, err)
				return nil
			}
			for i, line := range strings.Split(string(b), "\n") {
				if re.MatchString(line) && !importDialectLine.MatchString(line) {
					t.Errorf("%s:%d names a provider: %s", filepath.ToSlash(p), i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
	}
	goSrc := func(p string) bool { return strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") }
	for _, root := range []string{"internal", "cmd", "mobile", "sdk"} {
		scan(root, goSrc)
	}
	scan(filepath.FromSlash("web/ui"), func(p string) bool { return strings.HasSuffix(p, ".html") })
	scan(filepath.FromSlash("web/public"), func(p string) bool {
		return strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css")
	})
	scan(filepath.FromSlash("web/help/en"), func(p string) bool { return strings.HasSuffix(p, ".md") })
	for _, f := range []string{"web/locales/en.json", "web/i18n-meta/en.meta.json"} {
		scan(filepath.FromSlash(f), func(string) bool { return true })
	}
}
