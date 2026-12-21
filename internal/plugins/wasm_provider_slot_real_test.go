package plugins

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// REAL-PATH test of the provider setup slot (payments.providers): the real
// plugin source is built to wasm with its own toolchain call, loaded in the real
// WasmRuntime with its real manifest and every permission that manifest
// declares granted, and asked ui.view.ask / ui.action.ask like the slot does.
// It catches what a fake plugin cannot: a trap or a missing export in the
// plugin, a view/hook name that does not match the manifest, a document core
// refuses, a payment_connect call core answers differently than the plugin
// expects. Provider-neutral: core names no provider; the plugin comes from
// UT_PROVIDER_PLUGIN_SRC (a checkout of any payment plugin with a setup panel)
// or a sibling checkout; it SKIPS when there is none, so CI of core alone is
// not tied to another repo.

type ownedBackend struct {
	*fakeConnectBackend
	plugin, provider string
}

func (o *ownedBackend) OwnsProvider(_ context.Context, p, prov string) bool {
	return p == o.plugin && prov == o.provider
}
func (o *ownedBackend) Declared(ctx context.Context, p, prov string) bool {
	return o.OwnsProvider(ctx, p, prov)
}

func providerPluginSrc(t *testing.T) string {
	t.Helper()
	cands := []string{os.Getenv("UT_PROVIDER_PLUGIN_SRC"), "../../../wt-plugin-stripeapp", "../../../ut-plugin-payment-stripe"}
	for _, c := range cands {
		if c == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(c, "manifest.json")); err == nil {
			abs, _ := filepath.Abs(c)
			return abs
		}
	}
	t.Skip("no payment plugin checkout with a setup panel (set UT_PROVIDER_PLUGIN_SRC)")
	return ""
}

func TestProviderSlot_RealPluginWasm_DrawsAndConnects(t *testing.T) {
	src := providerPluginSrc(t)
	wasm := filepath.Join(t.TempDir(), "plugin.wasm")
	cmd := exec.Command("go", "build", "-o", wasm, "./src")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the plugin: %v\n%s", err, raw)
	}
	manifestRaw, err := os.ReadFile(filepath.Join(src, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ID          string   `json:"id"`
		Permissions []string `json:"permissions"`
		LinkHosts   []string `json:"link_hosts"`
		Hooks       []struct {
			Event string `json:"event"`
		} `json:"hooks"`
		Entries []struct {
			Type   string         `json:"type"`
			Key    string         `json:"key"`
			View   string         `json:"view"`
			Slot   string         `json:"slot"`
			Config map[string]any `json:"config"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		t.Fatal(err)
	}
	var view, provider string
	for _, e := range m.Entries {
		if e.Slot == "payments.providers" {
			view = e.View
		}
		if e.Type == "payment" && e.Config["connect"] != nil {
			provider = e.Key
		}
	}
	if view == "" || provider == "" {
		t.Skip("the plugin declares no payments.providers entry or connect payment entry")
	}
	hooked := map[string]bool{}
	for _, h := range m.Hooks {
		hooked[h.Event] = true
	}
	perms := map[string]bool{}
	for _, p := range m.Permissions {
		perms[p] = true
	}
	for _, need := range []string{"ui.view.ask", "ui.action.ask"} {
		if !hooked[need] {
			t.Fatalf("manifest has no hook for %s: the slot would get \"plugin gave no answer\"", need)
		}
	}
	for _, need := range []string{"events:receive", "ui:slot:payments.providers", "net:payment_broker", "storage"} {
		if !perms[need] {
			t.Fatalf("manifest declares no %s: the slot would be skipped or the flow lost", need)
		}
	}

	withInstalledManifest(t, m.ID, string(manifestRaw))
	d := hostfnTestDB(t)
	seedPlugin(t, d, m.ID)
	for _, p := range m.Permissions {
		grantPerm(t, d, m.ID, p)
	}
	w := NewWasmRuntime(t.TempDir())
	if err := w.load(context.Background(), m.ID, "1.0.0", wasm); err != nil {
		t.Fatalf("load the plugin wasm: %v", err)
	}
	w.mu.Lock()
	w.db = d
	w.mu.Unlock()

	cloud := map[string]string{
		"/start":  `{"flow_id":"f1","install_url":"https://marketplace.stripe.com/x?state=S","expires_in":600}`,
		"/status": `{"state":"waiting"}`,
	}
	fb, cc := connectFixture(t, cloud)
	SetConnectBackend(&ownedBackend{fakeConnectBackend: fb, plugin: m.ID, provider: provider})

	ask := func(ctx context.Context, typ string, payload map[string]any) map[string]any {
		t.Helper()
		body, _ := json.Marshal(payload)
		raw, err := w.HandleEvent(ctx, m.ID, Event{ID: "ev-" + typ, Type: typ, Timestamp: time.Now(), Payload: body})
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if len(raw) == 0 {
			t.Fatalf("%s: the plugin gave no answer (empty stdout)", typ)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: answer is not JSON: %v: %s", typ, err, raw)
		}
		return out
	}
	comps := func(a map[string]any) []map[string]any {
		doc, _ := a["document"].(map[string]any)
		if doc == nil {
			t.Fatalf("answer has no document: %v", a)
		}
		var out []map[string]any
		for _, c := range doc["components"].([]any) {
			out = append(out, c.(map[string]any))
		}
		return out
	}

	// 1. idle: a status line first, a Connect button that asks a manager.
	idle := comps(ask(context.Background(), "ui.view.ask", map[string]any{"view": view, "locale": "en", "params": map[string]string{"slot": "payments.providers"}}))
	if len(idle) == 0 {
		t.Fatal("the plugin answered an empty document (hidden card): the till refused the connect ops?")
	}
	if typ := idle[0]["type"]; typ != "text" && typ != "notice" && typ != "heading" {
		t.Fatalf("first component %v is not a status line", typ)
	}
	var start map[string]any
	for _, c := range idle {
		if c["type"] == "button" && c["action"] == "start" {
			start = c
		}
	}
	if start == nil || start["approve"] != "manager" {
		t.Fatalf("no start button asking the manager PIN: %v", idle)
	}

	// 2. a manager approved start: the plugin starts the flow through payment_connect and draws the QR.
	ctx := WithConnectApproval(context.Background(), ConnectApproval{By: "u_mgr", Role: "manager"})
	waiting := comps(ask(ctx, "ui.action.ask", map[string]any{"view": view, "action": "start", "approved": map[string]any{"by": "u_mgr", "role": "manager"}}))
	hasQR := false
	for _, c := range waiting {
		if c["type"] == "qr" && strings.HasPrefix(c["data"].(string), "https://marketplace.stripe.com/") {
			hasQR = true
		}
	}
	if !hasQR {
		t.Fatalf("no QR after start: %v", waiting)
	}
	// The same link, offered as a button for the till's own browser: it must
	// equal the QR data and sit on a host the plugin's own manifest allows.
	var qrData, href string
	for _, c := range waiting {
		switch c["type"] {
		case "qr":
			qrData, _ = c["data"].(string)
		case "link":
			href, _ = c["href"].(string)
		}
	}
	if href == "" || href != qrData {
		t.Fatalf("waiting state must carry a link equal to the QR data: link %q qr %q", href, qrData)
	}
	u, err := url.Parse(href)
	if err != nil || u.Scheme != "https" || !LinkHostAllowed(u.Hostname(), m.LinkHosts) {
		t.Fatalf("link %q is not https on the manifest's link_hosts %v", href, m.LinkHosts)
	}

	// 3. without the approval core stamps, the plugin refuses (the open flow stays, nothing new is started).
	again := comps(ask(context.Background(), "ui.action.ask", map[string]any{"view": view, "action": "start"}))
	refused := false
	for _, c := range again {
		if c["type"] == "notice" && strings.Contains(c["text"].(map[string]any)["key"].(string), "not_approved") {
			refused = true
		}
	}
	if !refused {
		t.Fatalf("a start without approval must say so: %v", again)
	}
	if n := startCalls(cc); n != 1 {
		t.Fatalf("the cloud saw %d start requests, want 1", n)
	}
}

func startCalls(c *connectCloud) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.reqs {
		if strings.HasPrefix(r, "POST ") && strings.Contains(r, "/start?") {
			n++
		}
	}
	return n
}
