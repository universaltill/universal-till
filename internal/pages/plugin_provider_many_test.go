package pages

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// Many providers (one per market) at once: three fake payment providers, demo,
// demo2 and demo3, each with its own setup entry. Core knows no provider by
// name: the slot, the manager PIN and the refresh work for any entry.

func manyProviderRig(t *testing.T) *approveRig {
	t.Helper()
	r := newApproveRig(t)
	if _, err := r.d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,config_json) VALUES
		('d1',?,'page','demo3','/plugin/views/demo3','Zeta Pay','{"view":"views.demo3","content_slot":"payments.providers"}'),
		('d2',?,'page','demo2','/plugin/views/demo2','alpha Pay','{"view":"views.demo2","content_slot":"payments.providers"}'),
		('d3',?,'page','demo','/plugin/views/demo','Mid Pay','{"view":"views.demo","content_slot":"payments.providers"}')`, viewPluginID, viewPluginID, viewPluginID); err != nil {
		t.Fatal(err)
	}
	// Each view answers with its own status line, a PIN-gated button and a refresh.
	r.h2().mu.Lock()
	r.h2().answer = func(ev plugins.Event) (json.RawMessage, error) {
		var p map[string]any
		_ = json.Unmarshal(ev.Payload, &p)
		view, _ := p["view"].(string)
		if ev.Type == pluginActionAskEvent {
			r.mu.Lock()
			r.asks = append(r.asks, p)
			r.mu.Unlock()
		}
		if view == "views.setup" {
			return json.RawMessage(`{"document":{"version":1,"components":[]}}`), nil // the original entry: hidden
		}
		return json.RawMessage(`{"document":{"version":1,"refresh":{"every_s":3},"components":[
			{"type":"notice","level":"info","text":{"literal":"Status of ` + view + `"}},
			{"type":"button","action":"start","label":{"literal":"Connect"},"approve":"manager","approve_summary":{"literal":"Connect ` + view + `"}}]}}`), nil
	}
	r.h2().mu.Unlock()
	return r
}

func (r *approveRig) h2() *viewHarness { return r.slotHarness.viewHarness }

func TestProvidersSlot_ManyProvidersDrawCollapsedInLabelOrderWithAStatusLine(t *testing.T) {
	r := manyProviderRig(t)
	body := r.draw().Body.String()
	if strings.Count(body, `<details class="plugin-slot-collapsed">`) != 3 {
		t.Fatalf("want 3 collapsed cards (the empty ones hidden):\n%s", body)
	}
	a, m, z := strings.Index(body, "alpha Pay"), strings.Index(body, "Mid Pay"), strings.Index(body, "Zeta Pay")
	if a < 0 || m < a || z < m {
		t.Fatalf("cards must be in label order (case-insensitive): alpha=%d mid=%d zeta=%d", a, m, z)
	}
	for _, v := range []string{"views.demo", "views.demo2", "views.demo3"} {
		if !strings.Contains(body, `<bdi>Status of `+v+`</bdi></span>`) {
			t.Errorf("no one-line status for %s in the summary:\n%s", v, body)
		}
	}
	if strings.Contains(body, "<details open") {
		t.Error("cards start collapsed")
	}
}

func TestProvidersSlot_PINAndRefreshWorkForEveryProvider(t *testing.T) {
	r := manyProviderRig(t)
	body := r.draw().Body.String()
	for _, p := range []string{"demo", "demo2", "demo3"} {
		route := "/plugin/views/" + p
		panel := pluginSlotEntryPanelID("payments.providers", pageRow("views", p))
		// Without a PIN: the dialog, and the plugin is not asked.
		before := r.askCount()
		rec := r.as(r.manager(), http.MethodPost, route, url.Values{"_action": {"start"}}, map[string]string{"HX-Target": panel})
		if rec.Header().Get("X-UT-Response") != "elevation-prompt" || !strings.Contains(rec.Body.String(), "Connect views."+p) || r.askCount() != before {
			t.Fatalf("%s: no PIN must show the dialog and not ask: %d asks=%d", p, rec.Code, r.askCount()-before)
		}
		// With the PIN: asked once, approver named.
		f := url.Values{"_action": {"start"}, "override_pin": {dataAPITestManagerPIN}, "_pt": {panel}}
		rec = r.as(r.manager(), http.MethodPost, route, f, map[string]string{"HX-Target": panel + "-alert"})
		if rec.Code != http.StatusOK || r.askCount() != before+1 {
			t.Fatalf("%s: approved post: %d asks=%d", p, rec.Code, r.askCount()-before)
		}
		if ap, _ := r.asks[len(r.asks)-1]["approved"].(map[string]any); ap["by"] != r.mgr {
			t.Errorf("%s: approved = %v", p, ap)
		}
		// Refresh: each card polls its own route; unchanged = 204.
		m := regexp.MustCompile(`hx-get="(` + regexp.QuoteMeta(route) + `\?[^"]*_refresh=1[^"]*)" hx-trigger="every 3s" hx-target="#` + panel + `"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("%s: no refresh poller in\n%s", p, body)
		}
		rec = r.as(r.manager(), http.MethodGet, html.UnescapeString(m[1]), nil, map[string]string{"HX-Target": panel})
		if rec.Code != http.StatusNoContent {
			t.Errorf("%s: unchanged refresh = %d", p, rec.Code)
		}
	}
}
