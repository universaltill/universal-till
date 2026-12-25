package plugins

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8740: a payment entry may declare how long its authorize may wait
// for the customer on the card machine (config authorize_wait_seconds). Core
// bounds it and names no provider.

func TestAuthorizeWaitFromConfig(t *testing.T) {
	cases := []struct {
		cfg  string
		want time.Duration
		ok   bool
	}{
		{``, 0, false},
		{`{}`, 0, false},
		{`not json`, 0, false},
		{`{"authorize_wait_seconds":165}`, 165 * time.Second, true},
		{`{"authorize_wait_seconds":"165"}`, 0, false}, // a string is not a declaration
		{`{"authorize_wait_seconds":165.5}`, 0, false},
		{`{"authorize_wait_seconds":0}`, 0, false},
		{`{"authorize_wait_seconds":-5}`, 0, false},
		{`{"authorize_wait_seconds":5}`, AuthorizeWaitMin, true},     // never below the ordinary gate
		{`{"authorize_wait_seconds":99999}`, AuthorizeWaitMax, true}, // bounded: a wedged plugin still ends
		{`{"AUTHORIZE_WAIT_SECONDS":165}`, 0, false},                 // exact key only
	}
	for _, c := range cases {
		got, ok := AuthorizeWaitFromConfig(c.cfg)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %v %v, want %v %v", c.cfg, got, ok, c.want, c.ok)
		}
	}
	if AuthorizeWaitMin != paymentGateTimeout || AuthorizeWaitMax != 5*time.Minute {
		t.Fatalf("bounds: min %v max %v", AuthorizeWaitMin, AuthorizeWaitMax)
	}
}

func TestAuthorizeWaitWidensOnlyThatEntrysAuthorize(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.authwait"
	seedPlugin(t, d, id)
	for _, e := range []struct{ key, cfg string }{{"machine", `{"authorize_wait_seconds":165}`}, {"plain_card", `{}`}} {
		if _, err := d.Exec(`INSERT INTO plugin_entries (id, plugin_id, type, key, label, trigger_event, config_json, is_active)
			VALUES (?, ?, 'payment', ?, ?, ?, ?, 1)`, "e-"+e.key, id, e.key, e.key, "payment."+e.key+".requested", e.cfg); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE plugins SET is_active = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	w := NewWasmRuntime(t.TempDir())
	w.db = d
	w.hasNet = map[string]bool{id: true} // Sync sets it from a granted net:* permission
	w.refreshTapEntries(context.Background(), d)

	if got := deadlineOf(w, id, "payment.machine.authorize"); got != 165*time.Second {
		t.Fatalf("declared authorize wait: got %v, want 165s", got)
	}
	if got := deadlineOf(w, id, "payment.machine.refund"); got != paymentGateTimeout {
		t.Fatalf("the refund of that entry keeps its own deadline, got %v", got)
	}
	if got := deadlineOf(w, id, "payment.plain_card.authorize"); got != paymentGateTimeout {
		t.Fatalf("an entry that declares nothing keeps 30 s, got %v", got)
	}
	if got := deadlineOf(w, id, "payment.machine.readers"); got >= paymentGateTimeout {
		t.Fatalf("a non-gate event got %v", got)
	}
	if got := deadlineOf(w, "com.other.plugin", "payment.machine.authorize"); got >= paymentGateTimeout {
		t.Fatalf("another plugin using the same entry key got %v", got)
	}
}

// Without a network permission the plugin cannot reach a machine: the declared
// wait gives it nothing.
func TestAuthorizeWaitNeedsANetworkPermission(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.authwait.nonet"
	seedPlugin(t, d, id)
	if _, err := d.Exec(`INSERT INTO plugin_entries (id, plugin_id, type, key, label, trigger_event, config_json, is_active)
		VALUES ('e-nn', ?, 'payment', 'machine', 'machine', 'payment.machine.requested', '{"authorize_wait_seconds":165}', 1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE plugins SET is_active = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	w := NewWasmRuntime(t.TempDir())
	w.db = d
	w.refreshTapEntries(context.Background(), d)
	if got := deadlineOf(w, id, "payment.machine.authorize"); got >= paymentGateTimeout {
		t.Fatalf("no network permission: got %v", got)
	}
}

// The plugin is told the deadline it REALLY gets: the runtime that sets the
// deadline also writes the value, so the two can never disagree (a plugin
// planning 165 s inside a 30 s call would be stopped before it could cancel).
func TestAuthorizeWaitIsStampedByTheRuntimeThatSetsTheDeadline(t *testing.T) {
	d := hostfnTestDB(t)
	const id = "com.test.authwait.stamp"
	seedPlugin(t, d, id)
	if _, err := d.Exec(`INSERT INTO plugin_entries (id, plugin_id, type, key, label, trigger_event, config_json, is_active)
		VALUES ('e-st', ?, 'payment', 'machine', 'machine', 'payment.machine.requested', '{"authorize_wait_seconds":165}', 1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE plugins SET is_active = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	w := NewWasmRuntime(t.TempDir())
	w.db = d
	w.refreshTapEntries(context.Background(), d)
	seconds := func(ev Event) (float64, bool) {
		var m map[string]any
		_, told := w.callDeadline(id, ev)
		if err := json.Unmarshal(told.Payload, &m); err != nil {
			t.Fatal(err)
		}
		v, ok := m[AuthorizeWaitField].(float64)
		return v, ok
	}
	auth := Event{Type: "payment.machine.authorize", Payload: []byte(`{"amount":100}`)}

	// No network permission: the deadline stays short, so nothing is promised,
	// and a value somebody put in the payload is taken out.
	if _, ok := seconds(auth); ok {
		t.Fatal("no widened deadline: the payload must carry no wait")
	}
	if _, ok := seconds(Event{Type: auth.Type, Payload: []byte(`{"amount":100,"authorize_wait_seconds":999}`)}); ok {
		t.Fatal("a wait the runtime did not grant must be removed")
	}

	w.hasNet = map[string]bool{id: true}
	if v, ok := seconds(auth); !ok || v != 165 {
		t.Fatalf("want 165, got %v %v", v, ok)
	}
	if v, _ := seconds(Event{Type: auth.Type, Payload: []byte(`{"authorize_wait_seconds":999}`)}); v != 165 {
		t.Fatalf("the runtime's value wins, got %v", v)
	}
	for _, ev := range []Event{
		{Type: "payment.machine.refund", Payload: []byte(`{"amount":100}`)},
		{Type: "payment.other.authorize", Payload: []byte(`{"amount":100}`)},
		{Type: auth.Type, Payload: auth.Payload, Hop: 1}, // a published event keeps the base deadline
	} {
		if _, ok := seconds(ev); ok {
			t.Fatalf("%s (hop %d) must carry no wait", ev.Type, ev.Hop)
		}
	}
	if _, got := w.callDeadline(id, Event{Type: "sale.completed", Payload: []byte(`{"a": 1}`)}); string(got.Payload) != `{"a": 1}` {
		t.Fatalf("other events are not touched, got %s", got.Payload)
	}
}

// ut-docs#8740: the shop chooses how long the card machine may wait for the
// customer (data.CardWaitMinutesKey: 2, 3 or 4 minutes, default 4). The
// granted wait is those minutes plus the plugin's closing margin, never more
// than the entry declared; an entry that declares nothing is not touched.
func authWaitRuntime(t *testing.T, id string, entries map[string]string) *WasmRuntime {
	t.Helper()
	d := hostfnTestDB(t)
	seedPlugin(t, d, id)
	for key, cfg := range entries {
		if _, err := d.Exec(`INSERT INTO plugin_entries (id, plugin_id, type, key, label, trigger_event, config_json, is_active)
			VALUES (?, ?, 'payment', ?, ?, ?, ?, 1)`, "e-"+key, id, key, key, "payment."+key+".requested", cfg); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE plugins SET is_active = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	w := NewWasmRuntime(t.TempDir())
	w.db = d
	w.hasNet = map[string]bool{id: true}
	w.refreshTapEntries(context.Background(), d)
	return w
}

func TestCardWaitSettingBoundsTheDeclaredAuthorizeWait(t *testing.T) {
	const id = "com.test.cardwait"
	w := authWaitRuntime(t, id, map[string]string{
		"machine":    `{"authorize_wait_seconds":285}`,
		"short":      `{"authorize_wait_seconds":100}`,
		"plain_card": `{}`,
		"tap":        `{"tap":true,"authorize_wait_seconds":285}`,
	})
	settings := data.NewSettingsRepo(w.db)
	for _, c := range []struct {
		stored string // "" = never set
		want   time.Duration
	}{
		{"", 285 * time.Second}, // default 4 minutes
		{"4", 285 * time.Second},
		{"3", 225 * time.Second},
		{"2", 165 * time.Second},
		// An invalid stored value is the default; the authorize never fails on it.
		{"1", 285 * time.Second},
		{"5", 285 * time.Second},
		{"0", 285 * time.Second},
		{"-3", 285 * time.Second},
		{"3.5", 285 * time.Second},
		{"three", 285 * time.Second},
		{" 2 ", 165 * time.Second},
	} {
		if c.stored != "" {
			if err := settings.Set(context.Background(), data.CardWaitMinutesKey, c.stored); err != nil {
				t.Fatal(err)
			}
		}
		if got := deadlineOf(w, id, "payment.machine.authorize"); got != c.want {
			t.Errorf("setting %q: authorize deadline %v, want %v", c.stored, got, c.want)
		}
		if c.want < AuthorizeWaitMin || c.want > AuthorizeWaitMax {
			t.Errorf("setting %q: %v is outside the authorize wait bounds", c.stored, c.want)
		}
		// Never more than the entry declared, whatever the shop chose.
		if got := deadlineOf(w, id, "payment.short.authorize"); got != 100*time.Second {
			t.Errorf("setting %q: an entry declaring 100 s got %v", c.stored, got)
		}
		if got := deadlineOf(w, id, "payment.plain_card.authorize"); got != paymentGateTimeout {
			t.Errorf("setting %q: an entry that declares nothing got %v, want 30 s", c.stored, got)
		}
		if got := deadlineOf(w, id, "payment.tap.authorize"); got != TapGateTimeout {
			t.Errorf("setting %q: a tap entry got %v, want %v", c.stored, got, TapGateTimeout)
		}
		if got := deadlineOf(w, id, "payment.machine.refund"); got != paymentGateTimeout {
			t.Errorf("setting %q: the refund got %v, want 30 s", c.stored, got)
		}
	}
}

// One call, one value: the deadline the call gets and the wait written into
// its payload come from a single read of the setting, so a change that lands
// while the call is being prepared cannot make the plugin plan for a longer
// call than it has.
func TestCardWaitDeadlineAndPayloadAreOneValue(t *testing.T) {
	const id = "com.test.cardwait.one"
	w := authWaitRuntime(t, id, map[string]string{"machine": `{"authorize_wait_seconds":285}`})
	// The setting changes between every read: 2 minutes, then 4, then 2 ...
	reads := 0
	w.cardWait = func() time.Duration {
		reads++
		if reads%2 == 1 {
			return 165 * time.Second
		}
		return 285 * time.Second
	}
	for i := 0; i < 4; i++ {
		before := reads
		timeout, ev := w.callDeadline(id, Event{Type: "payment.machine.authorize", Payload: []byte(`{"amount":100}`)})
		var m map[string]any
		if err := json.Unmarshal(ev.Payload, &m); err != nil {
			t.Fatal(err)
		}
		told, ok := m[AuthorizeWaitField].(float64)
		if !ok {
			t.Fatalf("call %d: the payload carries no wait: %s", i, ev.Payload)
		}
		if time.Duration(told)*time.Second != timeout {
			t.Fatalf("call %d: deadline %v but the plugin was told %v s", i, timeout, told)
		}
		if reads-before != 1 {
			t.Fatalf("call %d: the setting was read %d times, want once", i, reads-before)
		}
	}
	// A reader that fails or answers nonsense never fails or shortens the call below the gate.
	w.cardWait = func() time.Duration { return 0 }
	if timeout, _ := w.callDeadline(id, Event{Type: "payment.machine.authorize", Payload: []byte(`{}`)}); timeout != 285*time.Second {
		t.Fatalf("an unusable setting must give the default, got %v", timeout)
	}
}

// deadlineOf is the deadline a core-raised call of eventType really gets.
func deadlineOf(w *WasmRuntime, pluginID, eventType string) time.Duration {
	d, _ := w.callDeadline(pluginID, Event{Type: eventType})
	return d
}
