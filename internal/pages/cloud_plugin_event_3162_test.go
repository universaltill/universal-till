package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tetratelabs/wazero/sys"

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
	err       error // what the handler fails with, if set
}

// installEventPlugin seeds an active plugin holding perms, with a hook and a
// bus handler for its own-namespace event. It stands in for a verified
// first-party release (tapFirstParty) unless a test says otherwise.
func installEventPlugin(t *testing.T, dp *common.Deps, perms ...string) *eventPlugin {
	t.Helper()
	stubTapFirstParty(t, func(string) bool { return true })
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
			if p.err != nil {
				return nil, p.err
			}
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
	t.Run("plugin answers nothing (declines)", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		p.reply = ""
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		if err == nil || err.Error() != plugineventdeliver.CodePluginError {
			t.Fatalf("err %v", err)
		}
		if errors.Is(err, cloudsync.ErrPluginEventNotReady) {
			t.Fatal("a plugin on the bus that answers nothing has declined: final at once")
		}
	})
	t.Run("plugin fails for its own reason", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		p.err = errors.New("trap: canary-secret")
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		if err == nil || err.Error() != plugineventdeliver.CodePluginError || errors.Is(err, cloudsync.ErrPluginEventNotReady) {
			t.Fatalf("err %v, want a final plugin_error", err)
		}
	})
}

// Independent review 2026-12-23 B: a plugin that is not a verified
// first-party release never receives a cloud event, whatever it holds.
func TestCloudPluginEvent_NotFirstPartyIsRefused(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
	stubTapFirstParty(t, func(string) bool { return false })
	_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
	if err == nil || err.Error() != plugineventdeliver.CodeEventNotAllowed || p.asks.Load() != 0 {
		t.Fatalf("err %v asks %d, want event_not_allowed and no ask", err, p.asks.Load())
	}
	var details string
	if err := dp.Db.QueryRow(`SELECT COALESCE(MAX(data_json), '') FROM audit_log WHERE action = 'cloud_plugin_event' AND entity_id = ?`, p.id).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(details, plugineventdeliver.CodeEventNotAllowed) || strings.Contains(details, "canary") {
		t.Fatalf("audit %q: want the refusal, never the payload", details)
	}
}

// Independent review 2026-12-23 A: a plugin state that passes is
// cloudsync.ErrPluginEventNotReady (asked again, bounded), carrying the code
// posted if the tries run out.
func TestCloudPluginEvent_PassingStatesAreNotReady(t *testing.T) {
	notReady := func(t *testing.T, err error, code string) {
		t.Helper()
		if !errors.Is(err, cloudsync.ErrPluginEventNotReady) || err.Error() != code {
			t.Fatalf("err %v, want not-ready with code %s", err, code)
		}
	}
	t.Run("switched off for a moment", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		if _, err := dp.Db.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, p.id); err != nil {
			t.Fatal(err)
		}
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		notReady(t, err, plugineventdeliver.CodePluginNotInstalled)
	})
	t.Run("not on the bus (reloading)", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
		plugins.SharedBus(dp.Db).Unsubscribe(p.id)
		_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
		notReady(t, err, plugineventdeliver.CodePluginError)
	})
	for name, cause := range map[string]error{
		// wasm_runtime.go: waiting for a slot ends with the context's error.
		"no free call slot": fmt.Errorf("wasm handler: x has too many calls in flight: %w", context.DeadlineExceeded),
		// The guest killed at the runtime's own event deadline.
		"guest deadline": fmt.Errorf("wasm handler: %w", sys.NewExitError(sys.ExitCodeDeadlineExceeded)),
		// A Sync dropped or replaced the module while the call queued.
		"module reloading": fmt.Errorf("%w: x", plugins.ErrModuleNotLoaded),
	} {
		t.Run(name, func(t *testing.T) {
			_, dp := newSyncSalesTestDeps(t)
			p := installEventPlugin(t, dp, "cloud:directive", "events:receive")
			p.err = cause
			_, err := cloudDeliverPluginEvent(context.Background(), dp, p.directive())
			notReady(t, err, plugineventdeliver.CodePluginError)
		})
	}
}

// Review I3: the plugin_event port reports "could not verify now" as an
// error (not ready), "verified not first-party" as a plain false (final).
func TestPluginEventPorts_FirstPartyVerdict(t *testing.T) {
	_, dp := newPluginSettingsTestDeps(t)
	stubTapFirstParty(t, func(string) bool { return false })
	prev := tapFirstPartyVerdictFn
	t.Cleanup(func() { tapFirstPartyVerdictFn = prev })
	ports := pluginEventPorts{d: dp}
	tapFirstPartyVerdictFn = func(context.Context, *common.Deps, string) firstPartyVerdict { return firstPartyUnknown }
	if ok, err := ports.FirstParty(context.Background(), "com.example.x"); ok || err == nil {
		t.Fatalf("ok %v err %v, want not ready", ok, err)
	}
	tapFirstPartyVerdictFn = func(context.Context, *common.Deps, string) firstPartyVerdict { return firstPartyNo }
	if ok, err := ports.FirstParty(context.Background(), "com.example.x"); ok || err != nil {
		t.Fatalf("ok %v err %v, want a final no", ok, err)
	}
	stubTapFirstParty(t, func(string) bool { return true })
	if ok, err := ports.FirstParty(context.Background(), "com.example.x"); !ok || err != nil {
		t.Fatalf("ok %v err %v, want yes", ok, err)
	}
}

// Review S1: the port runs the verdict once and branches on that one
// answer; a stub whose answer changes between calls is asked exactly once.
func TestPluginEventPorts_FirstPartyVerdictAskedOnce(t *testing.T) {
	_, dp := newPluginSettingsTestDeps(t)
	resetTapFirstPartyCache()
	prev := tapFirstPartyVerdictFn
	t.Cleanup(func() { tapFirstPartyVerdictFn = prev; resetTapFirstPartyCache() })
	ports := pluginEventPorts{d: dp}
	for name, answers := range map[string][]firstPartyVerdict{
		"unknown then yes": {firstPartyUnknown, firstPartyYes},
		"no then yes":      {firstPartyNo, firstPartyYes},
		"yes then unknown": {firstPartyYes, firstPartyUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			resetTapFirstPartyCache()
			calls := 0
			tapFirstPartyVerdictFn = func(context.Context, *common.Deps, string) firstPartyVerdict {
				v := answers[min(calls, len(answers)-1)]
				calls++
				return v
			}
			ok, err := ports.FirstParty(context.Background(), "com.example.x")
			if calls != 1 {
				t.Fatalf("verdict asked %d times, want once", calls)
			}
			switch answers[0] {
			case firstPartyYes:
				if !ok || err != nil {
					t.Fatalf("ok %v err %v, want yes", ok, err)
				}
			case firstPartyNo:
				if ok || err != nil {
					t.Fatalf("ok %v err %v, want a final no", ok, err)
				}
			default:
				if ok || err == nil {
					t.Fatalf("ok %v err %v, want not ready", ok, err)
				}
			}
		})
	}
}
