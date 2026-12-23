package cloudsync

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Independent review 2026-12-23 A: a plugin_event the plugin could not take
// for a passing reason (call timed out, no free call slot, not on the bus,
// switched off for a moment) stays pending and is asked again on the next
// tick, at most pluginEventMaxTries times per directive id; then the last
// code is posted as the final failure, once. A real answer, a decline or a
// refusal is final at once, as before.

func pluginEventDir(id string) map[string]any {
	return map[string]any{"id": id, "type": "plugin_event", "payload": goodPluginEvent()}
}

func (nt *notYetTill) triesMark(id string) (string, bool) {
	v, ok, err := data.NewSettingsRepo(nt.db).Get(context.Background(), PluginEventTriesPrefix+id)
	if err != nil {
		nt.t.Fatal(err)
	}
	return v, ok && v != ""
}

func TestTickPluginEvent_NotReadyIsAskedAgainThenFinalOnce(t *testing.T) {
	for _, code := range []string{"plugin_error", "plugin_not_installed"} {
		t.Run(code, func(t *testing.T) {
			nt := newNotYetTill(t, "pe-tries-"+code+".db", pluginEventDir("pe-t1"), pluginEventMaxTries+2)
			calls := 0
			hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
				calls++
				return "", PluginEventNotReady(code)
			}}
			for i := 1; i < pluginEventMaxTries; i++ {
				if res := nt.tick(hooks); len(res) != 0 {
					t.Fatalf("try %d posted %v, want the directive left pending", i, res)
				}
				if calls != i {
					t.Fatalf("try %d: the plugin was asked %d times, want once per tick", i, calls)
				}
				if _, ok := nt.triesMark("pe-t1"); !ok {
					t.Fatalf("try %d: no tries mark stored", i)
				}
			}
			res := nt.tick(hooks)
			if len(res) != 1 || res[0]["status"] != "failed" || res[0]["message"] != code {
				t.Fatalf("after %d tries posted %v, want one failed %s", pluginEventMaxTries, res, code)
			}
			if _, ok := nt.triesMark("pe-t1"); ok {
				t.Fatal("a settled directive left its tries mark behind")
			}
			// Re-delivered (the cloud has not seen the post yet): the stored
			// result is re-posted, the plugin is not asked again.
			res = nt.tick(hooks)
			if calls != pluginEventMaxTries {
				t.Fatalf("the plugin was asked %d times, want %d", calls, pluginEventMaxTries)
			}
			if len(res) != 2 || res[1]["status"] != "failed" || res[1]["message"] != code {
				t.Fatalf("re-delivery posted %v", res)
			}
		})
	}
}

func TestTickPluginEvent_NotReadyThenAnswered(t *testing.T) {
	nt := newNotYetTill(t, "pe-tries-recover.db", pluginEventDir("pe-t2"), 3)
	ready := false
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		if !ready {
			return "", PluginEventNotReady("plugin_error")
		}
		return `{"result":"accepted"}`, nil
	}}
	if res := nt.tick(hooks); len(res) != 0 {
		t.Fatalf("not ready posted %v", res)
	}
	ready = true
	res := nt.tick(hooks)
	if len(res) != 1 || res[0]["status"] != "applied" || res[0]["message"] != `{"result":"accepted"}` {
		t.Fatalf("posted %v, want the answer", res)
	}
	if _, ok := nt.triesMark("pe-t2"); ok {
		t.Fatal("an answered directive left its tries mark behind")
	}
}

func TestTickPluginEvent_DeclineAndRefusalAreFinalAtOnce(t *testing.T) {
	for name, hook := range map[string]func(context.Context, PluginEventDirective) (string, error){
		"declined": func(context.Context, PluginEventDirective) (string, error) { return `{"result":"declined"}`, nil },
		"refused":  func(context.Context, PluginEventDirective) (string, error) { return "", errors.New("plugin_error") },
	} {
		t.Run(name, func(t *testing.T) {
			nt := newNotYetTill(t, "pe-tries-final-"+name+".db", pluginEventDir("pe-t3"), 1)
			if res := nt.tick(Hooks{DeliverPluginEvent: hook}); len(res) != 1 {
				t.Fatalf("posted %v, want the result at once", res)
			}
			if _, ok := nt.triesMark("pe-t3"); ok {
				t.Fatal("a final result left a tries mark")
			}
		})
	}
}

// The unbounded till-busy retry (a database read failed) does not use up the
// plugin's tries.
func TestTickPluginEvent_TillBusyDoesNotCountATry(t *testing.T) {
	nt := newNotYetTill(t, "pe-tries-busy.db", pluginEventDir("pe-t4"), pluginEventMaxTries+1)
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		return "", ErrPluginEventRetry
	}}
	for i := 0; i <= pluginEventMaxTries; i++ {
		if res := nt.tick(hooks); len(res) != 0 {
			t.Fatalf("till busy posted %v", res)
		}
	}
	if _, ok := nt.triesMark("pe-t4"); ok {
		t.Fatal("till busy counted a try")
	}
}

// A mark whose directive the cloud withdrew is dropped once it is a week old.
func TestTickPluginEvent_WithdrawnDirectivesTriesMarkIsForgotten(t *testing.T) {
	nt := newNotYetTill(t, "pe-tries-forget.db", pluginEventDir("pe-new"), 1)
	old := "1 " + nt.now.Add(-notYetForget-time.Hour).Format(time.RFC3339Nano)
	if err := data.NewSettingsRepo(nt.db).Set(context.Background(), PluginEventTriesPrefix+"pe-withdrawn", old); err != nil {
		t.Fatal(err)
	}
	nt.tick(Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		return "", PluginEventNotReady("plugin_error")
	}})
	if _, ok := nt.triesMark("pe-withdrawn"); ok {
		t.Fatal("a week-old tries mark was kept")
	}
	if _, ok := nt.triesMark("pe-new"); !ok {
		t.Fatal("the live directive's mark was dropped")
	}
}

// The tries marks are this till's own bookkeeping: never synced over the LAN.
func TestPluginEventTriesPrefixIsPerTill(t *testing.T) {
	for _, p := range data.PerTillSettingPrefixes {
		if p == PluginEventTriesPrefix {
			return
		}
	}
	t.Fatalf("%s is not in data.PerTillSettingPrefixes", PluginEventTriesPrefix)
}
