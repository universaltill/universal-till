package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugineventdeliver"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0121 section 9 (ut-docs#3162): the plugin_event hook against the real
// permission, hook and bus plumbing. The plugin and its event are made up.

var eventPluginSeq atomic.Int32

type eventPlugin struct {
	id, event string
	asks      atomic.Int32
	got       atomic.Value // string: the payload the plugin saw
	reply     string
}

// installEventPlugin seeds an active plugin holding perms, with a hook and a
// bus handler for its own-namespace event.
func installEventPlugin(t *testing.T, dp *common.Deps, perms ...string) *eventPlugin {
	t.Helper()
	id := fmt.Sprintf("com.test.cloudevent%d", eventPluginSeq.Add(1))
	p := &eventPlugin{id: id, event: id + ".thing.created", reply: `{"result":"accepted"}`}
	d := dp.Db
	if _, err := d.Exec(`INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		VALUES (?, '1.0.0', 't', 'wasm', './plugin.wasm', 'file://x', 'x', '0.0.1', '1.0', datetime('now'))`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?, 't', '1.0.0', './plugin.wasm', 'wasm', 1)`, id); err != nil {
		t.Fatal(err)
	}
	repo := data.NewPluginRepo(d)
	if err := repo.InsertPluginPermissions(context.Background(), nil, id, perms); err != nil {
		t.Fatal(err)
	}
	for _, perm := range perms {
		if err := repo.SetPermission(context.Background(), id, perm, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?, ?, ?, 'thing.apply', 1)`, id+"-h", id, p.event); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.SharedBus(d).SubscribeWithHandler(context.Background(), id, []string{p.event},
		func(_ context.Context, ev plugins.Event) (json.RawMessage, error) {
			p.asks.Add(1)
			p.got.Store(string(ev.Payload))
			return json.RawMessage(p.reply), nil
		}); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *eventPlugin) directive() cloudsync.PluginEventDirective {
	return cloudsync.PluginEventDirective{DirectiveID: "d-1", PluginID: p.id, Event: p.event, Payload: json.RawMessage(`{"v":1,"name":"canary-name"}`)}
}

func TestCloudPluginEvent_HookIsWired(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	if buildCloudHooks(dp, func(context.Context) {}).DeliverPluginEvent == nil {
		t.Fatal("plugin_event has no hook: the cloud would be told it is not supported")
	}
}

func TestCloudPluginEvent_DeliversToThatPluginAndAudits(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
	other := installEventPlugin(t, dp, "cloud:directive", "events:receive")
	got, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
	if err != nil || got != `{"result":"accepted"}` {
		t.Fatalf("got %q err %v", got, err)
	}
	if p.asks.Load() != 1 || other.asks.Load() != 0 {
		t.Fatalf("asks: target %d, other %d", p.asks.Load(), other.asks.Load())
	}
	if seen, _ := p.got.Load().(string); seen != `{"v":1,"name":"canary-name"}` {
		t.Fatalf("the plugin saw %q", seen)
	}
	var n int
	var details string
	if err := dp.Db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(data_json), '') FROM audit_log WHERE action = 'cloud_plugin_event' AND entity_id = ?`, p.id).Scan(&n, &details); err != nil {
		t.Fatal(err)
	}
	if n != 1 || !strings.Contains(details, p.event) || !strings.Contains(details, "applied") || strings.Contains(details, "canary") {
		t.Fatalf("audit rows %d details %q: want one row with the event and result, never the payload", n, details)
	}
}

func TestCloudPluginEvent_Refusals(t *testing.T) {
	t.Run("plugin not installed", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		_, err := cloudDeliverPluginEvent(context.Background(), dp, cloudsync.PluginEventDirective{
			DirectiveID: "d", PluginID: "com.test.absent", Event: "com.test.absent.thing.created", Payload: json.RawMessage(`{}`)})
		if err == nil || err.Error() != plugineventdeliver.CodePluginNotInstalled {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("no cloud:directive", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "events:receive")
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		if err == nil || err.Error() != plugineventdeliver.CodeEventNotAllowed || p.asks.Load() != 0 {
			t.Fatalf("err %v asks %d", err, p.asks.Load())
		}
	})
	t.Run("another plugin's event", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		other := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		d := p.directive()
		d.Event = other.event
		_, err := cloudDeliverPluginEvent(context.Background(), dp, d)
		if err == nil || err.Error() != plugineventdeliver.CodeEventNotAllowed || other.asks.Load() != 0 || p.asks.Load() != 0 {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("a core event name", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		d := p.directive()
		d.Event = "sale.completed"
		_, err := cloudDeliverPluginEvent(context.Background(), dp, d)
		if err == nil || err.Error() != plugineventdeliver.CodeEventNotAllowed {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("replica", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		if err := dp.Settings.Set(context.Background(), "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
			t.Fatal(err)
		}
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		if err == nil || err.Error() != plugineventdeliver.CodeMainTillRequired || p.asks.Load() != 0 {
			t.Fatalf("err %v asks %d", err, p.asks.Load())
		}
	})
	t.Run("plugin answers nothing", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		p.reply = ""
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		if err == nil || err.Error() != plugineventdeliver.CodePluginError {
			t.Fatalf("err %v", err)
		}
	})
}
