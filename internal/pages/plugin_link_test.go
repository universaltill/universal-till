package pages

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

// The `link` view component in a slot card: an https link on the plugin's own
// manifest link_hosts is drawn as a new-tab button and the full URL as text;
// a host the manifest does not list is refused like any invalid component.

const linkDoc = `{"document":{"version":1,"components":[
	{"type":"text","text":{"literal":"Waiting"}},
	{"type":"link","href":"%s","label":{"literal":"Open the link here"}}]}}`

func installLinkManifest(t *testing.T, h *slotHarness, hosts string) {
	t.Helper()
	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	t.Cleanup(func() { paths.Init(prev) })
	var version string
	if err := h.d.Db.QueryRow(`SELECT version FROM plugins WHERE id = ? AND is_active = 1`, viewPluginID).Scan(&version); err != nil {
		t.Fatalf("the view plugin has no active row: %v", err)
	}
	dir := filepath.Join(root, "plugins", viewPluginID, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m := `{"id":"` + viewPluginID + `","name":"t","version":"` + version + `","entrypoint":"./plugin.wasm","runtime":"wasm"` + hosts + `}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(m), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProvidersSlot_LinkIsANewTabButtonPlusTheFullURL(t *testing.T) {
	h := providersHarness(t)
	installLinkManifest(t, h, `,"link_hosts":["example.com","*.example.com"]`)
	url := "https://shop.example.com/oauth/v2/authorize?client_id=ca_x&state=" + strings.Repeat("S", 400) + "&b=1"
	h.answerWith(strings.Replace(linkDoc, "%s", url, 1))
	h.otherWith(`{"document":{"version":1,"components":[]}}`, 0)
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d", rec.Code)
	}
	anchor := `href="` + strings.ReplaceAll(url, "&", "&amp;") + `" target="_blank" rel="noopener noreferrer"`
	if !strings.Contains(body, anchor) {
		t.Errorf("no new-tab anchor with noopener noreferrer:\n%s", body)
	}
	if !strings.Contains(body, "Open the link here") {
		t.Errorf("button label missing")
	}
	// The full URL as text, never truncated.
	text := `data-testid="plugin-view-link-url">` + strings.ReplaceAll(url, "&", "&amp;") + `</p>`
	if !strings.Contains(body, text) {
		t.Errorf("the full URL must be drawn as text:\n%s", body)
	}
}

func TestProvidersSlot_LinkOnAHostTheManifestDoesNotListIsNotDrawn(t *testing.T) {
	h := providersHarness(t)
	installLinkManifest(t, h, `,"link_hosts":["example.com"]`)
	h.answerWith(strings.Replace(linkDoc, "%s", "https://evil.example.net/x", 1))
	h.otherWith(`{"document":{"version":1,"components":[]}}`, 0)
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	if strings.Contains(rec.Body.String(), "evil.example.net") || strings.Contains(rec.Body.String(), "Open the link here") {
		t.Fatalf("a link to an unlisted host was drawn:\n%s", rec.Body.String())
	}
}

func TestProvidersSlot_NoLinkHostsMeansNoLink(t *testing.T) {
	h := providersHarness(t)
	installLinkManifest(t, h, ``)
	h.answerWith(strings.Replace(linkDoc, "%s", "https://example.com/x", 1))
	h.otherWith(`{"document":{"version":1,"components":[]}}`, 0)
	rec := h.do(http.MethodGet, "/ui/slot/payments.providers", nil, true)
	if strings.Contains(rec.Body.String(), "example.com/x") {
		t.Fatalf("a plugin without link_hosts drew a link:\n%s", rec.Body.String())
	}
}
