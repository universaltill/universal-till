package cloudsync

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Independent review 2026-12-23 A: a plugin_event the plugin could not take
// for a passing reason (call timed out, no free call slot, not on the bus,
// switched off for a moment) stays pending and is asked again on the next
// tick, spaced and bounded by time (I1); then the last code is posted as
// the final failure, once. A real answer, a decline or a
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

// I1: the bound is time, not ticks. A not-ready event is asked at most once
// per pluginEventRetrySpacing; it is final only once BOTH pluginEventMaxTries
// asks were made AND pluginEventMinWait passed since the first.
func TestTickPluginEvent_NotReadyIsAskedAgainThenFinalOnce(t *testing.T) {
	for _, code := range []string{"plugin_error", "plugin_not_installed"} {
		t.Run(code, func(t *testing.T) {
			nt := newNotYetTill(t, "pe-tries-"+code+".db", pluginEventDir("pe-t1"), pluginEventMaxTries+4)
			calls := 0
			hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
				calls++
				return "", PluginEventNotReady(code)
			}}
			for i := 1; i <= pluginEventMaxTries; i++ {
				if res := nt.tick(hooks); len(res) != 0 {
					t.Fatalf("try %d posted %v, want the directive left pending", i, res)
				}
				if calls != i {
					t.Fatalf("try %d: the plugin was asked %d times, want once per spacing", i, calls)
				}
				if _, ok := nt.triesMark("pe-t1"); !ok {
					t.Fatalf("try %d: no tries mark stored", i)
				}
				nt.now = nt.now.Add(pluginEventRetrySpacing)
			}
			// Enough tries, not enough time: still pending.
			if res := nt.tick(hooks); len(res) != 0 {
				t.Fatalf("after %d tries in %s posted %v: the time bound is not met", calls, pluginEventMaxTries*pluginEventRetrySpacing, res)
			}
			nt.now = nt.now.Add(pluginEventMinWait)
			res := nt.tick(hooks)
			if len(res) != 1 || res[0]["status"] != "failed" || res[0]["message"] != code {
				t.Fatalf("after %d tries and %s posted %v, want one failed %s", calls, pluginEventMinWait, res, code)
			}
			if _, ok := nt.triesMark("pe-t1"); ok {
				t.Fatal("a settled directive left its tries mark behind")
			}
			asked := calls
			// Re-delivered (the cloud has not seen the post yet): the stored
			// result is re-posted, the plugin is not asked again.
			res = nt.tick(hooks)
			if calls != asked {
				t.Fatalf("the plugin was asked again after the final answer")
			}
			if len(res) != 2 || res[1]["status"] != "failed" || res[1]["message"] != code {
				t.Fatalf("re-delivery posted %v", res)
			}
		})
	}
}

// I1: kicks in between (CloudSyncNow) do not ask again within the spacing,
// and the mark (on the database) is all the state, so a restart keeps it.
func TestTickPluginEvent_KicksWithinTheSpacingAskOnce(t *testing.T) {
	nt := newNotYetTill(t, "pe-tries-kicks.db", pluginEventDir("pe-k"), 7)
	calls := 0
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		calls++
		return "", PluginEventNotReady("plugin_error")
	}}
	for i := 0; i < 5; i++ {
		nt.tick(hooks)
		nt.now = nt.now.Add(10 * time.Second)
	}
	if calls != 1 {
		t.Fatalf("5 kicks within a minute asked %d times, want 1", calls)
	}
	v, ok := nt.triesMark("pe-k")
	if !ok {
		t.Fatal("no mark")
	}
	n, first, last, parsed := parsePluginEventTries(v)
	if !parsed || n != 1 || first.IsZero() || last.IsZero() {
		t.Fatalf("mark %q: want one try with first and last times", v)
	}
	nt.now = nt.now.Add(pluginEventRetrySpacing)
	nt.tick(hooks)
	if calls != 2 {
		t.Fatalf("after the spacing asked %d times, want 2", calls)
	}
}

// I2: after the first not-ready answer from a plugin in a tick, its other
// pending events wait for the next tick, their marks untouched.
func TestTickPluginEvent_HungPluginIsAskedOncePerTick(t *testing.T) {
	nt := newNotYetTill(t, "pe-tries-hung.db", pluginEventDir("pe-h1"), 3)
	nt.cloud.mu.Lock()
	for i := range nt.cloud.batches {
		nt.cloud.batches[i] = []map[string]any{pluginEventDir("pe-h1"), pluginEventDir("pe-h2"), pluginEventDir("pe-h3")}
	}
	nt.cloud.mu.Unlock()
	calls := 0
	hooks := Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		calls++
		return "", PluginEventNotReady("plugin_error")
	}}
	nt.tick(hooks)
	if calls != 1 {
		t.Fatalf("one tick asked a hung plugin %d times, want 1", calls)
	}
	for _, id := range []string{"pe-h2", "pe-h3"} {
		if _, ok := nt.triesMark(id); ok {
			t.Fatalf("%s: a skipped event counted a try", id)
		}
	}
}

// I5 (b): the marks are written without a change context, so they never
// enter the setting history the cloud receives.
func TestTickPluginEvent_TriesMarkIsNotUploaded(t *testing.T) {
	nt := newNotYetTill(t, "pe-tries-upload.db", pluginEventDir("pe-u"), 1)
	nt.tick(Hooks{DeliverPluginEvent: func(context.Context, PluginEventDirective) (string, error) {
		return "", PluginEventNotReady("plugin_error")
	}})
	if _, ok := nt.triesMark("pe-u"); !ok {
		t.Fatal("no mark")
	}
	rows, err := data.NewSettingsRepo(nt.db).ChangeLogToUpload(context.Background(), nt.now, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.HasPrefix(r.Key, PluginEventTriesPrefix) {
			t.Fatalf("the tries mark %q is in the cloud history upload", r.Key)
		}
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
	nt.now = nt.now.Add(pluginEventRetrySpacing)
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
