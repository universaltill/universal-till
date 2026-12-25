package cloudsync

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
)

// plugin_event (ADR-0121 section 9, ut-docs#3162, #8637): the cloud addresses
// one event to one installed plugin on the main till. This package decodes
// the envelope and hands it to an injected hook; which plugin, what the event
// means and what the answer says are not its business.

func TestPluginEventIsMainTillOnly(t *testing.T) {
	if !mainTillOnlyTypes["plugin_event"] {
		t.Fatal("plugin_event must be main-till only")
	}
	if catalogTypes["plugin_event"] || deviceReportTypes["plugin_event"] {
		t.Fatal("plugin_event changes neither the catalogue nor the device report")
	}
}

func TestApplyPluginEvent_NilHookUnsupported(t *testing.T) {
	status, msg := apply(context.Background(), directive{ID: "d", Type: "plugin_event", Payload: map[string]any{}}, Hooks{})
	if status != "failed" || msg != "plugin_event is not supported on this till" {
		t.Fatalf("%q %q", status, msg)
	}
}

func goodPluginEvent() map[string]any {
	return map[string]any{"plugin_id": "com.example.one", "event": "com.example.one.thing.created", "payload": `{"v":1,"n":"x"}`}
}

func TestApplyPluginEvent_Decode(t *testing.T) {
	var got PluginEventDirective
	calls := 0
	hooks := Hooks{DeliverPluginEvent: func(_ context.Context, d PluginEventDirective) (string, error) {
		calls++
		got = d
		return `{"result":"ok"}`, nil
	}}
	for name, mut := range map[string]func(m map[string]any){
		"no plugin":          func(m map[string]any) { delete(m, "plugin_id") },
		"blank plugin":       func(m map[string]any) { m["plugin_id"] = "  " },
		"plugin not string":  func(m map[string]any) { m["plugin_id"] = 4.0 },
		"plugin too long":    func(m map[string]any) { m["plugin_id"] = strings.Repeat("a", 129) },
		"no event":           func(m map[string]any) { delete(m, "event") },
		"event too long":     func(m map[string]any) { m["event"] = strings.Repeat("a", 257) },
		"no payload":         func(m map[string]any) { delete(m, "payload") },
		"payload not string": func(m map[string]any) { m["payload"] = map[string]any{"v": 1.0} },
		"payload not json":   func(m map[string]any) { m["payload"] = `{"v":` },
		"payload not object": func(m map[string]any) { m["payload"] = `[1,2]` },
		"payload trailing":   func(m map[string]any) { m["payload"] = `{"v":1} {"v":2}` },
		"payload too large":  func(m map[string]any) { m["payload"] = `{"v":"` + strings.Repeat("a", 64<<10) + `"}` },
	} {
		m := goodPluginEvent()
		mut(m)
		status, msg := apply(context.Background(), directive{ID: "d", Type: "plugin_event", Payload: m}, hooks)
		if status != "failed" || msg != "invalid_request" {
			t.Errorf("%s: %q %q, want failed invalid_request", name, status, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("hook ran %d times for bad payloads", calls)
	}
	status, msg := apply(context.Background(), directive{ID: "d1", Type: "plugin_event", Payload: goodPluginEvent()}, hooks)
	if status != "applied" || msg != `{"result":"ok"}` || calls != 1 {
		t.Fatalf("status %q msg %q calls %d", status, msg, calls)
	}
	if got.DirectiveID != "d1" || got.PluginID != "com.example.one" || got.Event != "com.example.one.thing.created" || string(got.Payload) != `{"v":1,"n":"x"}` {
		t.Fatalf("decoded %+v", got)
	}
}

func TestApplyPluginEvent_HookErrors(t *testing.T) {
	mk := func(err error) Hooks {
		return Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) { return "", err }}
	}
	status, msg := apply(context.Background(), directive{ID: "d", Type: "plugin_event", Payload: goodPluginEvent()}, mk(errors.New("plugin_error")))
	if status != "failed" || msg != "plugin_error" {
		t.Fatalf("terminal: %q %q", status, msg)
	}
	status, _ = apply(context.Background(), directive{ID: "d", Type: "plugin_event", Payload: goodPluginEvent()}, mk(ErrPluginEventRetry))
	if status != statusRetry {
		t.Fatalf("a till-state failure must leave the directive pending, got %q", status)
	}
}

// End to end through Tick: delivered once, the answer posted as the result,
// and a re-delivered directive re-posts the first answer without asking the
// plugin again.
func TestTickPluginEvent_DeliveredOnceAndAnswerRePosted(t *testing.T) {
	calls := 0
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		calls++
		return `{"result":"accepted"}`, nil
	}}
	cloud := redeliverTwice(t, "pluginevent.db", map[string]any{"id": "pe-1", "type": "plugin_event", "payload": goodPluginEvent()}, hooks)
	if calls != 1 {
		t.Fatalf("the plugin was asked %d times for one directive", calls)
	}
	res := cloud.snapshot()
	if res[1]["status"] != "applied" || res[1]["message"] != `{"result":"accepted"}` {
		t.Fatalf("result %+v", res[1])
	}
}

func TestTickPluginEvent_ReplicaLeavesItPending(t *testing.T) {
	cloud := &fakeCloud{directives: []map[string]any{{"id": "pe-2", "type": "plugin_event", "payload": goodPluginEvent()}}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	d := openMigratedDB(t, "pluginevent-replica.db")
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url', 'http://10.0.0.2:8080')`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) { calls++; return "{}", nil }}
	if err := Tick(context.Background(), testCfg(srv.URL), d.DB, hooks); err != nil {
		t.Fatal(err)
	}
	cloud.mu.Lock()
	defer cloud.mu.Unlock()
	if calls != 0 || len(cloud.results) != 0 {
		t.Fatalf("a replica delivered (%d) or answered (%v) a main-till directive", calls, cloud.results)
	}
}

// The plugin's reply is plugin content: it goes to the cloud as the result,
// never into the till log. The posted-result log line for plugin_event names
// the status only; other directive types keep their message in the line.
func TestTickPluginEvent_ReplyNotLogged(t *testing.T) {
	var buf lockedBuf
	t.Cleanup(logging.CaptureForTest(&buf))
	const secret = "reply-text-only-the-cloud-sees"
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		return `{"result":"` + secret + `"}`, nil
	}}
	cloud := redeliverTwice(t, "pluginevent-log.db", map[string]any{"id": "pe-3", "type": "plugin_event", "payload": goodPluginEvent()}, hooks)
	if res := cloud.snapshot(); res[1]["message"] != `{"result":"`+secret+`"}` {
		t.Fatalf("the reply must still reach the cloud as the result: %+v", res[1])
	}
	logged := buf.String()
	if strings.Contains(logged, secret) {
		t.Fatalf("the plugin's reply reached the till log:\n%s", logged)
	}
	if !strings.Contains(logged, "directive pe-3 (plugin_event) applied") {
		t.Fatalf("the posted result must still be logged with its status:\n%s", logged)
	}

	stock := Hooks{AdjustStock: func(context.Context, string, string, string, float64, string) (string, error) {
		return "adjusted", nil
	}}
	redeliverTwice(t, "pluginevent-log-stock.db", stockDirective("st-3", nil), stock)
	if !strings.Contains(buf.String(), "directive st-3 (adjust_stock) applied: adjusted") {
		t.Fatalf("other directive types keep their message in the log line:\n%s", buf.String())
	}
}
