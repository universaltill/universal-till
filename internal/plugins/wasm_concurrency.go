package plugins

import (
	"context"
	"strings"
	"sync"
)

// wasmConcurrencyLimits returns the host's ceiling on concurrent WASM calls
// per plugin and across all plugins (ADR-0121 §2 platform ceilings,
// ut-docs#3154). Host constants, never manifest-overridable. Mobile gets
// half: the interpreter is slower and the tablet has less RAM.
func wasmConcurrencyLimits(goos string) (perPlugin, global int) {
	if goos == "android" || goos == "ios" {
		return 2, 8
	}
	return 4, 16
}

// JobCaps returns how many plugin jobs (ADR-0121 §8, ut-docs#3908) may
// run at once per plugin and across all plugins on goos, derived from the
// call gate's slots so the knowledge stays here. A job holds one ordinary
// slot for its whole run, so per plugin it may take at most perPlugin-1
// (one ordinary slot stays free for the plugin's own page asks; the
// reserved sale-path slot is never a job's) and never more than two;
// across plugins at most (global-1)/2, half of the ordinary slots. Mobile:
// 1 and 3; desktop: 2 and 7. A job past either cap is refused, never
// queued — a queued job would wait for a slot with its deadline ticking.
func JobCaps(goos string) (perPlugin, global int) {
	per, glob := wasmConcurrencyLimits(goos)
	return max(min(2, per-1), 1), max((glob-1)/2, 1)
}

// isSalePathEvent reports whether eventType may use the slot reserved per
// plugin and globally, so a plugin (or all plugins) saturated by ordinary
// work can never block checkout. ADR-0121 §2: any ".ask" / ".authorize"
// point and "fiscal.sign.*" (plus ".refund", the payment gate's other
// half). The export/import data transfers are ".ask" by name but run for
// up to 30 s / 5 min; they are job-like work, and letting them hold the
// reserved slot would defeat it, so they stay ordinary. So do the "ui.*"
// asks (ui.view.ask / ui.action.ask, ut-docs#3160): ADR-0121 §2 says
// "ui.* calls ... never take a reserved slot".
func isSalePathEvent(eventType string) bool {
	// plugin.records.received.ask (ut-docs#3697) is a record delivery from
	// the replica sync loop, never part of a sale: it must not take the
	// reserved slot a tax.rate.ask needs.
	// tips.suggest.* (ut-docs#7108, contracts/tips-suggest.md) is the
	// reports payout form asking for a suggestion: a back-office ask that is
	// explicitly non-reserved, so it may never hold the sale-path slot.
	// fiscal.provider.status.ask (ut-docs#7296) is the owner-fired Test/Recover
	// of the connect screen: up to 5 s of network I/O, never part of a sale, so
	// two presses may not hold the signer's reserved slot a fiscal.sign.ask needs.
	// fiscal.record.ask (ut-docs#8927) comes after a closed day or a cash
	// movement, never inside a sale. fiscal.export.ask (ut-docs#8977) is asked
	// by the daily fetch of the export files.
	if eventType == FiscalProviderStatusAskEvent || eventType == FiscalRecordAskEvent || eventType == FiscalExportAskEvent || strings.HasPrefix(eventType, "ui.") || strings.HasPrefix(eventType, "tips.suggest.") || eventType == RecordsReceivedEvent || isExportClassEvent(eventType) || isImportClassEvent(eventType) {
		return false
	}
	return strings.HasSuffix(eventType, ".ask") ||
		strings.HasPrefix(eventType, "fiscal.sign.") ||
		isPaymentGateClassEvent(eventType) ||
		isPaymentCancelEvent(eventType) ||
		isPaymentSeamEvent(eventType)
}

// paymentSeams are the payment.<key>.<seam> hooks whose answer the till waits
// for while a customer or a manager stands at it (payment-provider-contract.md,
// core seams of 2026-12-24): blocking, sale-path, and their answers logged
// through the redaction of an authorize answer.
var paymentSeams = map[string]bool{
	"status": true, // ut-docs#6577
}

// isPaymentSeamEvent reports whether eventType is payment.<key>.<seam>.
func isPaymentSeamEvent(eventType string) bool {
	rest, ok := strings.CutPrefix(eventType, "payment.")
	i := strings.LastIndexByte(rest, '.')
	return ok && i > 0 && paymentSeams[rest[i+1:]]
}

// isPaymentCancelEvent: payment.<key>.cancel, the cashier's Cancel of a card
// payment (ut-docs#8740). It is a second call into the plugin whose authorize
// is still holding a slot, so as an ordinary call it could never start on a
// till with two slots per plugin, and the customer waited out the whole wait.
func isPaymentCancelEvent(eventType string) bool {
	rest, ok := strings.CutPrefix(eventType, "payment.")
	key, isCancel := strings.CutSuffix(rest, ".cancel")
	return ok && isCancel && key != ""
}

// wasmCallGate caps concurrent WASM calls (ADR-0121 §2). One slot per
// plugin and one globally are reserved for sale-path events: an ordinary
// call is admitted only while at least two slots remain free at both
// levels, a sale-path call while one does. A call that can't be admitted
// waits for a release or its own deadline.
//
// event_publish (ADR-0121 §3, ut-docs#3871) is asynchronous by design: a
// published event is enqueued only after the publishing instance exits and
// runs off the subscriber's drainer as ordinary work (hop > 0 is never
// sale-path — isSalePathCall), so a publish chain never waits on a slot
// while holding one and can't starve checkout (mobile has one ordinary slot).
type wasmCallGate struct {
	mu        sync.Mutex
	perCap    int
	globalCap int
	total     int
	perPlugin map[string]int
	held      map[string]bool // plugins being switched (tryHold)
	changed   chan struct{}   // closed and replaced on every release
}

func newWasmCallGate(perCap, globalCap int) *wasmCallGate {
	return &wasmCallGate{
		perCap:    perCap,
		globalCap: globalCap,
		perPlugin: map[string]int{},
		held:      map[string]bool{},
		changed:   make(chan struct{}),
	}
}

// acquire blocks until pluginID may start one more call, or ctx ends. The
// returned release is idempotent.
func (g *wasmCallGate) acquire(ctx context.Context, pluginID string, salePath bool) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	reserve := 1
	if salePath {
		reserve = 0
	}
	for {
		g.mu.Lock()
		if !g.held[pluginID] && g.perPlugin[pluginID] < g.perCap-reserve && g.total < g.globalCap-reserve {
			g.perPlugin[pluginID]++
			g.total++
			g.mu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { g.release(pluginID) }) }, nil
		}
		wait := g.changed
		g.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (g *wasmCallGate) release(pluginID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total--
	if g.perPlugin[pluginID]--; g.perPlugin[pluginID] <= 0 {
		delete(g.perPlugin, pluginID)
	}
	close(g.changed)
	g.changed = make(chan struct{})
}

// tryHold keeps every new call into pluginID waiting until release, while its
// files are replaced (ADR-0287). Refused while a call into it runs or it is
// held already. A call that waited then runs on the version loaded by then.
func (g *wasmCallGate) tryHold(pluginID string) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held[pluginID] || g.perPlugin[pluginID] > 0 {
		return nil, false
	}
	g.held[pluginID] = true
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			delete(g.held, pluginID)
			close(g.changed)
			g.changed = make(chan struct{})
		})
	}, true
}

// TryHoldPlugin is tryHold for the till's switch. Without a runtime there is
// no call to wait for.
func (w *WasmRuntime) TryHoldPlugin(pluginID string) (release func(), ok bool) {
	if w == nil || w.calls == nil {
		return func() {}, true
	}
	return w.calls.tryHold(pluginID)
}
