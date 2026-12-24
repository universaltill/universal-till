package pages

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// holdCall is one call the fake plugin got.
type holdCall struct {
	Hook, EventID string
	Payload       map[string]any
}

// holdPlugin is a fake card plugin with hold, capture and release hooks.
// answer[hook] gives the answer of the n-th call of that hook (1-based):
// "TIMEOUT" fails the call, "EXIT:<json>" exits non-zero printing json.
type holdPlugin struct {
	mu     sync.Mutex
	calls  []holdCall
	answer map[string]func(n int) string
}

func (p *holdPlugin) got(hook string) []holdCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []holdCall
	for _, c := range p.calls {
		if c.Hook == hook {
			out = append(out, c)
		}
	}
	return out
}

func seedHoldPlugin(t *testing.T, dp *common.Deps, config string, hooks ...string) *holdPlugin {
	t.Helper()
	const pluginID = "com.universaltill.payment-demo"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := dp.Db.Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	exec(`INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, is_deprecated, min_pos_version, api_version, published_at)
	      VALUES (?, '1.0.0', 'Demo Pay', 'demo', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', 'auth', 'site', '[]', 0, '0.0.0', '1', datetime('now'))`, pluginID)
	exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?, 'Demo Pay', '1.0.0', 'demo.wasm', 'wasm', 1)`, pluginID)
	exec(`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, config_json, is_active)
	      VALUES ('e1', ?, 'demopay', 'Demo Pay', 'payment', 'payment.demopay.requested', ?, 1)`, pluginID, config)
	exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('p1', ?, 'events:receive', 1)`, pluginID)
	p := &holdPlugin{answer: map[string]func(int) string{}}
	bus := plugins.SharedBus(dp.Db)
	var events []string
	for i, h := range hooks {
		ev := "payment.demopay." + h
		events = append(events, ev)
		exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?, ?, ?, 'handle', 1)`, "h"+string(rune('a'+i)), pluginID, ev)
		bus.SetEventMode(ev, plugins.Blocking)
	}
	if _, err := bus.SubscribeWithHandler(context.Background(), pluginID, events, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		hook := ev.Type[len("payment.demopay."):]
		var payload map[string]any
		_ = json.Unmarshal(ev.Payload, &payload)
		p.mu.Lock()
		p.calls = append(p.calls, holdCall{Hook: hook, EventID: ev.ID, Payload: payload})
		n := 0
		for _, c := range p.calls {
			if c.Hook == hook {
				n++
			}
		}
		f := p.answer[hook]
		p.mu.Unlock()
		a := `{"ok":true}`
		if f != nil {
			a = f(n)
		}
		switch {
		case a == "TIMEOUT":
			return nil, errors.New("context deadline exceeded")
		case len(a) > 5 && a[:5] == "EXIT:":
			return nil, &plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(a[5:])}
		}
		return json.RawMessage(a), nil
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

const holdEntry = `{"hold":true}`

var allHoldHooks = []string{"authorize", "capture", "release", "refund"}

func holdsOn(t *testing.T, dp *common.Deps) {
	t.Helper()
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), holdsEnabledKey, "true"); err != nil {
		t.Fatal(err)
	}
}

func placeTestHold(t *testing.T, dp *common.Deps, p *holdPlugin) data.PaymentHold {
	t.Helper()
	p.answer["authorize"] = func(int) string {
		return `{"outcome":"approved","held":true,"transaction_ref":"pi_1","expires_at":"2026-12-31T10:00:00Z"}`
	}
	h, err := placeHold(context.Background(), dp, holdRequest{Method: "demopay", Amount: money.FromMinor(5000), Currency: "GBP"})
	if err != nil || h.State != data.HoldHeld {
		t.Fatalf("place = %+v, %v", h, err)
	}
	return h
}

func TestHold_OffByDefaultAndOnlyForAFullEntry(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	seedHoldPlugin(t, dp, holdEntry, allHoldHooks...)
	ctx := context.Background()
	if holdCapable(ctx, dp, "demopay") {
		t.Fatal("holds offered with the switch off")
	}
	if _, err := placeHold(ctx, dp, holdRequest{Method: "demopay", Amount: money.FromMinor(5000), Currency: "GBP"}); !errors.Is(err, errHoldNotOffered) {
		t.Fatalf("place with the switch off: %v", err)
	}
	holdsOn(t, dp)
	if !holdCapable(ctx, dp, "demopay") {
		t.Fatal("full entry not capable")
	}
}

func TestHold_EntryWithoutReleaseOrHoldFlagIsNotCapable(t *testing.T) {
	for _, c := range []struct {
		name, config string
		hooks        []string
	}{
		{"no release", holdEntry, []string{"authorize", "capture"}},
		{"no flag", `{}`, allHoldHooks},
		{"tap entry", `{"hold":true,"tap":true}`, allHoldHooks},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, dp := newFiscalSignDeps(t)
			seedHoldPlugin(t, dp, c.config, c.hooks...)
			holdsOn(t, dp)
			if holdCapable(context.Background(), dp, "demopay") {
				t.Fatal("capable")
			}
		})
	}
}

// A hold is asked with hold:true under hold:<id>; it is not a sale.
func TestHold_PlaceAsksOnceAndRecordsNoSale(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	p := seedHoldPlugin(t, dp, holdEntry, allHoldHooks...)
	holdsOn(t, dp)
	h := placeTestHold(t, dp, p)
	calls := p.got("authorize")
	if len(calls) != 1 || calls[0].EventID != "hold:"+h.ID || calls[0].Payload["hold"] != true || calls[0].Payload["amount"] != float64(5000) {
		t.Fatalf("authorize calls = %+v", calls)
	}
	if h.TransactionRef != "pi_1" || h.ExpiresAt != "2026-12-31T10:00:00Z" {
		t.Fatalf("hold = %+v", h)
	}
	var sales int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM sales`).Scan(&sales)
	if sales != 0 {
		t.Fatalf("sales = %d, a hold is not a sale", sales)
	}
	total, _ := data.NewPaymentHoldRepo(dp.Db).HeldTotal(context.Background(), "GBP")
	if total != 5000 {
		t.Fatalf("held total = %d", total)
	}
}

// An approval without held:true means money was taken: it is sent back.
func TestHold_ChargedInsteadOfHeldIsSentBack(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	p := seedHoldPlugin(t, dp, holdEntry, allHoldHooks...)
	holdsOn(t, dp)
	p.answer["authorize"] = func(int) string { return `{"outcome":"approved","transaction_ref":"ch_9"}` }
	p.answer["refund"] = func(int) string { return `{"outcome":"refunded"}` }
	h, err := placeHold(context.Background(), dp, holdRequest{Method: "demopay", Amount: money.FromMinor(5000), Currency: "GBP"})
	if err == nil || h.State != data.HoldGone || h.Reason != holdReasonChargedSentBack {
		t.Fatalf("hold = %+v, %v", h, err)
	}
	r := p.got("refund")
	if len(r) != 1 || r[0].Payload["reversal"] != true || r[0].Payload["authorize_request_id"] != "hold:"+h.ID || r[0].Payload["amount"] != float64(5000) {
		t.Fatalf("refunds = %+v", r)
	}
}

// Only a listed decline is a decline; anything else stays unknown.
func TestHold_PlaceDeclineAndUnknown(t *testing.T) {
	for _, c := range []struct{ answer, want string }{
		{`EXIT:{"decline_code":"hold_not_supported"}`, data.HoldDeclined},
		{`EXIT:{"decline_code":"card_declined"}`, data.HoldDeclined},
		{`EXIT:{"decline_code":"outcome_unknown"}`, data.HoldUnknown},
		{"TIMEOUT", data.HoldUnknown},
		{`{"outcome":"approved","held":true}`, data.HoldUnknown}, // no transaction_ref
		{`{"outcome":"pending"}`, data.HoldUnknown},
	} {
		t.Run(c.answer, func(t *testing.T) {
			_, dp := newFiscalSignDeps(t)
			p := seedHoldPlugin(t, dp, holdEntry, allHoldHooks...)
			holdsOn(t, dp)
			p.answer["authorize"] = func(int) string { return c.answer }
			h, err := placeHold(context.Background(), dp, holdRequest{Method: "demopay", Amount: money.FromMinor(5000), Currency: "GBP"})
			if err == nil || h.State != c.want {
				t.Fatalf("hold = %+v, %v; want %s", h, err, c.want)
			}
			if len(p.got("refund")) != 0 {
				t.Fatal("a refund was sent")
			}
		})
	}
}

// The till crashes after the capture was written down but before an answer.
// After the restart a release is refused without asking, and only the same
// capture event is sent again. Once captured, nothing more is sent.
func TestHold_CrashBetweenHoldAndCaptureNeverCapturesTwice(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	p := seedHoldPlugin(t, dp, holdEntry, allHoldHooks...)
	holdsOn(t, dp)
	h := placeTestHold(t, dp, p)
	ctx := context.Background()

	if _, err := runHoldOp(ctx, dp, h.ID, data.HoldOpCapture, money.FromMinor(5001)); !errors.Is(err, data.ErrHoldAmount) {
		t.Fatalf("capture above the hold: %v", err)
	}
	if len(p.got("capture")) != 0 {
		t.Fatal("over-capture reached the plugin")
	}
	// Crash: the capture is written down, the process dies before asking.
	op, err := data.NewPaymentHoldRepo(dp.Db).BeginOp(ctx, h.ID, data.HoldOpCapture, 4200)
	if err != nil {
		t.Fatal(err)
	}
	// Restart: boot lists the hold, sends nothing.
	if n := listOpenHoldsAtBoot(ctx, dp); n != 1 {
		t.Fatalf("listed at boot = %d", n)
	}
	if len(p.got("capture"))+len(p.got("release")) != 0 {
		t.Fatal("boot sent something")
	}
	if _, err := runHoldOp(ctx, dp, h.ID, data.HoldOpRelease, money.FromMinor(0)); !errors.Is(err, data.ErrHoldBusy) {
		t.Fatalf("release during an open capture: %v", err)
	}
	if _, err := runHoldOp(ctx, dp, h.ID, data.HoldOpCapture, money.FromMinor(4000)); !errors.Is(err, data.ErrHoldBusy) {
		t.Fatalf("another capture amount: %v", err)
	}
	if len(p.got("release")) != 0 {
		t.Fatal("release reached the plugin")
	}
	p.answer["capture"] = func(n int) string {
		if n == 1 {
			return "TIMEOUT"
		}
		return `{"ok":true,"captured_amount":4200}`
	}
	got, err := runHoldOp(ctx, dp, h.ID, data.HoldOpCapture, money.FromMinor(4200))
	if err == nil || got.State != data.HoldCapturing {
		t.Fatalf("unclear capture = %+v, %v", got, err)
	}
	got, err = runHoldOp(ctx, dp, h.ID, data.HoldOpCapture, money.FromMinor(4200))
	if err != nil || got.State != data.HoldCaptured || got.CapturedMinor != 4200 || got.CaptureRef != "pi_1" {
		t.Fatalf("capture = %+v, %v", got, err)
	}
	if _, err := runHoldOp(ctx, dp, h.ID, data.HoldOpCapture, money.FromMinor(4200)); !errors.Is(err, data.ErrHoldBusy) {
		t.Fatalf("capture after captured: %v", err)
	}
	calls := p.got("capture")
	if len(calls) != 2 || calls[0].EventID != op.EventID || calls[1].EventID != op.EventID {
		t.Fatalf("capture calls = %+v, want twice %s", calls, op.EventID)
	}
	c := calls[0].Payload
	if c["amount"] != float64(4200) || c["held_amount"] != float64(5000) || c["transaction_ref"] != "pi_1" || c["authorize_request_id"] != "hold:"+h.ID {
		t.Fatalf("capture payload = %+v", c)
	}
}

func TestHold_ReleaseAnswers(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	p := seedHoldPlugin(t, dp, holdEntry, allHoldHooks...)
	holdsOn(t, dp)
	h := placeTestHold(t, dp, p)
	ctx := context.Background()
	p.answer["release"] = func(n int) string {
		if n == 1 {
			return `{"ok":false,"error":"still_held"}`
		}
		return `EXIT:{"error":"hold_gone"}`
	}
	got, err := runHoldOp(ctx, dp, h.ID, data.HoldOpRelease, money.FromMinor(0))
	if err == nil || got.State != data.HoldHeld {
		t.Fatalf("still_held = %+v, %v", got, err)
	}
	got, err = runHoldOp(ctx, dp, h.ID, data.HoldOpRelease, money.FromMinor(0))
	if err != nil || got.State != data.HoldGone {
		t.Fatalf("hold_gone = %+v, %v", got, err)
	}
	r := p.got("release")
	if len(r) != 2 || r[0].EventID != "release:"+h.ID+":1" || r[1].EventID != "release:"+h.ID+":2" {
		t.Fatalf("release calls = %+v", r)
	}
	if _, ok := r[0].Payload["amount"]; ok {
		t.Fatal("release carries an amount")
	}
}
