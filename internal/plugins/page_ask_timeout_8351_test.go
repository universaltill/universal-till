package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"
)

// ut-docs#8351: Android and iOS run plugins in wazero's interpreter, many
// times slower than compiled code. A plugin page (ui.view.ask) and its
// buttons (ui.action.ask) get 5 s there. Nothing else changes, anywhere.

var allGOOS = []string{"android", "ios", "linux", "darwin", "windows"}

func interprets(goos string) bool { return goos == "android" || goos == "ios" }

func TestPageAsk_DeadlinePerPlatform_8351(t *testing.T) {
	w := NewWasmRuntime(t.TempDir())
	w.hasNet = map[string]bool{"com.test.net": true}
	for _, goos := range allGOOS {
		w.goos = goos
		want := 2 * time.Second
		if interprets(goos) {
			want = 5 * time.Second
		}
		for _, ev := range []string{"ui.view.ask", "ui.action.ask"} {
			if got := deadlineOf(w, "com.test.page", ev); got != want {
				t.Errorf("%s %s = %v, want %v", goos, ev, got, want)
			}
			// A plugin with a network permission already has more: never narrowed.
			if got := deadlineOf(w, "com.test.net", ev); got != w.netTimeout {
				t.Errorf("%s %s with net = %v, want %v", goos, ev, got, w.netTimeout)
			}
			// Named like a page ask, but raised by a plugin or a schedule.
			for _, e := range []Event{{Type: ev, Hop: 1}, {Type: ev, Scheduled: true}} {
				if got, _ := w.callDeadline("com.test.page", e); got != 2*time.Second {
					t.Errorf("%s %s hop %d scheduled %v = %v, want 2s", goos, ev, e.Hop, e.Scheduled, got)
				}
			}
		}
	}
}

// Every other event keeps the limit it had, on every platform.
func TestPageAsk_OtherEventsKeepTheirDeadline_8351(t *testing.T) {
	w := NewWasmRuntime(t.TempDir())
	w.hasNet = map[string]bool{"com.test.net": true}
	base, net := 2*time.Second, 10*time.Second
	cases := []struct {
		event        string
		plain, onNet time.Duration
	}{
		{"payment.card.authorize", base, paymentGateTimeout},
		{"payment.card.refund", base, paymentGateTimeout},
		{"payment.card.cancel", base, net},
		{"payment.card.requested", base, net},
		{"payment.card.readers", base, net},
		{"tax.rate.ask", base, net},
		{"charge.policy.ask", base, net},
		{"receipt.policy.ask", base, net},
		{FiscalSignStartEvent, base, net},
		{FiscalSignAskEvent, base, FiscalSignTimeout}, // ut-docs#9002; the till itself stops after 10 s outside a day closing
		{FiscalOrderStartEvent, base, net},
		{"sale.completed", base, net},
		{"ui.settings.options.ask", base, net},
		{"ui.settings.test.ask", base, net},
		{"ui.view.render", base, net},
		{"tips.suggest.ask", base, net},
		{"catalog.identify", base, net},
		{"export.requested.ask", exportTimeout, exportTimeout},
		{"import.requested.ask", importTimeout, importTimeout},
	}
	for _, goos := range allGOOS {
		w.goos = goos
		for _, c := range cases {
			if got := deadlineOf(w, "com.test.page", c.event); got != c.plain {
				t.Errorf("%s %s = %v, want %v", goos, c.event, got, c.plain)
			}
			if got := deadlineOf(w, "com.test.net", c.event); got != c.onNet {
				t.Errorf("%s %s with net = %v, want %v", goos, c.event, got, c.onNet)
			}
		}
	}
}

// loopModule is (module (func (loop br 0)) (export "_start" (func 0))): a
// page that never ends by itself.
var loopModule = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
	0x03, 0x02, 0x01, 0x00,
	0x07, 0x0a, 0x01, 0x06, '_', 's', 't', 'a', 'r', 't', 0x00, 0x00,
	0x0a, 0x09, 0x01, 0x07, 0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x0b,
}

var emptyModule = []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}

// The worst case on a tablet: as many slow pages run as the till allows (one
// per plugin, seven in all), and one more page waits for each of them. Every
// call a sale or a card payment makes still starts at once, in the very
// plugin whose page is slow, because a page never takes the reserved slot.
func TestPageAsk_SlowPagesNeverDelayASale_8351(t *testing.T) {
	w := NewWasmRuntime(t.TempDir())
	defer w.rt.Close(context.Background())
	w.goos = "android"
	perPlugin, global := wasmConcurrencyLimits("android")
	w.calls = newWasmCallGate(perPlugin, global)

	// The interpreter, as on the tablet.
	rt := wazero.NewRuntimeWithConfig(context.Background(), wazero.NewRuntimeConfigInterpreter().WithCloseOnContextDone(true))
	defer rt.Close(context.Background())
	loop, err := rt.CompileModule(context.Background(), loopModule)
	if err != nil {
		t.Fatal(err)
	}
	quick, err := rt.CompileModule(context.Background(), emptyModule)
	if err != nil {
		t.Fatal(err)
	}
	setModule := func(id string, m wazero.CompiledModule) {
		w.mu.Lock()
		w.modules[id], w.modRT[id] = m, rt
		w.mu.Unlock()
	}
	pagesCtx, stopPages := context.WithCancel(context.Background())
	pages := (global - 1) * 2
	ended := make(chan error, pages)
	defer func() {
		stopPages()
		for range pages {
			<-ended
		}
	}()
	for i := range global - 1 {
		id := fmt.Sprintf("com.test.page%d", i)
		setModule(id, loop)
		for _, ev := range []string{"ui.view.ask", "ui.action.ask"} {
			go func() {
				_, err := w.HandleEvent(pagesCtx, id, Event{Type: ev})
				ended <- err
			}()
		}
	}
	running := func() (total int) {
		w.calls.mu.Lock()
		defer w.calls.mu.Unlock()
		return w.calls.total
	}
	for start := time.Now(); running() < global-1; time.Sleep(time.Millisecond) {
		if time.Since(start) > 2*time.Second {
			t.Fatalf("only %d slow pages run, want %d", running(), global-1)
		}
	}

	const id = "com.test.page0"
	setModule(id, quick) // the page in progress keeps the module it started with
	for _, ev := range []string{
		"tax.rate.ask", "charge.policy.ask", "receipt.policy.ask",
		FiscalSignStartEvent, FiscalSignAskEvent,
		"payment.card.authorize", "payment.card.refund", "payment.card.cancel",
	} {
		start := time.Now()
		if _, err := w.HandleEvent(context.Background(), id, Event{Type: ev, Payload: json.RawMessage(`{}`)}); err != nil {
			t.Errorf("%s while pages are slow: %v", ev, err)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s waited %v for a slow page", ev, took)
		}
	}
	if got := running(); got != global-1 {
		t.Fatalf("%d slow pages left, want %d: the sale calls were not measured against running pages", got, global-1)
	}
}

// A running page holds no lock of the event bus. If it did, a plugin update
// or a reload in that moment would wait for the page, and every sale after it
// would wait for the reload.
func TestPageAsk_SlowPageHoldsNoBusLock_8351(t *testing.T) {
	d := hostfnTestDB(t)
	bus := NewEventBus(d)
	for id, ev := range map[string]string{"com.test.page": "ui.action.ask", "com.test.tax": "tax.rate.ask"} {
		seedPlugin(t, d, id)
		grantPerm(t, d, id, "events:receive")
		if _, err := d.Exec(`INSERT INTO plugin_hooks(id,plugin_id,event,action,is_active) VALUES(?,?,?,'h',1)`, id+"-h", id, ev); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE plugins SET is_active = 1 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	started, release := make(chan struct{}), make(chan struct{})
	slow := func(context.Context, Event) (json.RawMessage, error) {
		close(started)
		<-release
		return json.RawMessage(`{}`), nil
	}
	quick := func(context.Context, Event) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}
	if _, err := bus.SubscribeWithHandler(t.Context(), "com.test.page", []string{"ui.action.ask"}, slow); err != nil {
		t.Fatal(err)
	}
	pageEnded := make(chan error, 1)
	go func() {
		_, _, err := bus.AskPlugin(context.Background(), "com.test.page", "ui.action.ask", map[string]any{})
		pageEnded <- err
	}()
	<-started

	sale := make(chan error, 1)
	go func() {
		bus.ResetSubscribers() // the reload
		if _, err := bus.SubscribeWithHandler(context.Background(), "com.test.tax", []string{"tax.rate.ask"}, quick); err != nil {
			sale <- err
			return
		}
		_, ok, err := bus.Ask(context.Background(), "tax.rate.ask", map[string]any{})
		if err == nil && !ok {
			err = fmt.Errorf("nobody answered tax.rate.ask")
		}
		sale <- err
	}()
	select {
	case err := <-sale:
		if err != nil {
			t.Errorf("sale ask: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("a reload and the sale after it waited for a slow page")
	}
	close(release)
	if err := <-pageEnded; err != nil {
		t.Errorf("page: %v", err)
	}
}
