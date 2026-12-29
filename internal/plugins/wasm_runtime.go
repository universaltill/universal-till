package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/sys"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/secrets"
)

// sharedBus is the process-wide event bus. Publishers and the wasm runtime
// must share one instance: subscriptions are in-memory, so a bus constructed
// per-publish can never have subscribers.
var (
	sharedBus     *EventBus
	sharedBusOnce sync.Once
)

// SharedBus returns the singleton event bus for this process, rebound to the
// caller's live db handle (one db per process in production; tests open and
// close several, and hook/permission checks must not hit a closed one).
func SharedBus(db *sql.DB) *EventBus {
	sharedBusOnce.Do(func() { sharedBus = NewEventBus(db) })
	if db != nil {
		sharedBus.SetDB(db)
	}
	return sharedBus
}

// WasmRuntime executes runtime:"wasm" plugins in-process (ADR-0001, spec in
// docs architecture/wasm-runtime.md). Modules are WASI commands: compiled
// once at load, instantiated per event with the event JSON on stdin.
type WasmRuntime struct {
	// warmMu serialises WarmInstalled (ut-docs#8091). Lock order: warmMu is
	// taken before mu; nothing holding mu calls WarmInstalled.
	warmMu   sync.Mutex
	mu       sync.Mutex
	rt       wazero.Runtime
	modules  map[string]wazero.CompiledModule // plugin id → compiled module
	versions map[string]string                // plugin id → compiled version
	// Persistent compile cache (ut-docs#3912, wasm_compile_cache.go). rt
	// never uses it; cachedRT does, built when the cache in cacheDir is
	// first opened. modRT is the runtime each module was compiled in
	// (instances must be made there); absent → rt.
	cacheDir    string // "" = no cache
	cacheOpened bool
	cache       *wasmCompileCache // nil = none (or not opened yet)
	cachedRT    wazero.Runtime
	modRT       map[string]wazero.Runtime
	lastLoad    map[string]wasmLoadOutcome // plugin id → how its module was last obtained
	// Parallel first compile (ut-docs#3921, wasm_compile_warm.go): warmed
	// marks plugins whose entry the parallel pass just wrote, until their
	// load; compileWorkers caps the compiles at once (0 = GOMAXPROCS).
	warmed         map[string]bool
	compileWorkers int
	timeout        time.Duration
	// abandoned counts compiles still running on their own goroutine (every
	// ctx-bounded compile, wasm_compile_cache.go compileModule), so DryAskWasm
	// closes its runtime only after they end (ut-docs#7682).
	abandoned sync.WaitGroup
	// idleSweep is how often the per-generation sweeper closes idle plugin
	// databases, idleMaxAge how long a store may sit unused first
	// (ut-docs#7241). Fields so a test can shorten them.
	idleSweep  time.Duration
	idleMaxAge time.Duration
	netTimeout time.Duration   // wider deadline for plugins holding net:*
	hasNet     map[string]bool // plugin id → granted net:* permission
	hasTCP     map[string]bool // plugin id → granted tcp:* permission (raw device transport)
	// tapEntries is plugin id → payment entry keys declaring tap: true
	// (ut-docs#6455); their authorize/refund dispatches get TapGateTimeout.
	tapEntries map[string]map[string]bool
	// authWait is plugin id → payment entry key → the authorize wait that
	// entry declares (AuthorizeWaitFromConfig, ut-docs#8740). Tap entries keep
	// TapGateTimeout and are not listed.
	authWait map[string]map[string]time.Duration
	// cardWait, when set (tests), answers the shop's card wait in place of
	// the settings read (cardWaitLimit).
	cardWait func() time.Duration
	// relayPlugins: plugins with an active payment entry reached through the
	// cloud relay (isRelayEntryConfig); they get the network deadlines.
	relayPlugins map[string]bool
	httpClient   *http.Client // http_request egress client; nil → defaultPluginHTTPClient
	db           *sql.DB      // for host functions; set by Sync
	baseDir      string
	unsubGen     int           // bumped per sync so stale handlers no-op
	goos         string        // the platform (goruntime.GOOS); a field so tests can set it
	calls        *wasmCallGate // concurrent-call caps, sale-path slot reserved (ut-docs#3154)
	// publishRate is event_publish's per-plugin token bucket (ut-docs#3871).
	publishRate *publishRateLimiter
	// bus, when set (tests), receives published events instead of SharedBus.
	bus *EventBus
	// queueWait bounds how long a queued non-blocking event waits for a
	// call slot before its run deadline starts (ut-docs#3171).
	queueWait time.Duration
	// drainCtx ends the drainers' slot waits at Close; drainStop cancels it.
	drainCtx  context.Context
	drainStop context.CancelFunc
	// wg tracks the per-plugin event-channel drainer goroutines Sync starts,
	// so Close can wait for them to exit at shutdown (ut-docs#380). The
	// schedule tickers and their in-flight ticks are tracked here too.
	wg sync.WaitGroup
	// sched is the schedule ticker's clock, jitter, permission and fire
	// seams (ADR-0121 §8, ut-docs#3161); zero fields mean the real ones.
	sched scheduleDeps
	// schedStop cancels the current Sync generation's schedule tickers.
	schedStop context.CancelFunc
	// schedActive counts running schedule tickers, schedRunsInFlight the
	// ticks they have handed to the plugin and that are still running.
	schedActive       atomic.Int64
	schedRunsInFlight atomic.Int64
	// schedBusy holds plugin id + "\x00" + event while that schedule's tick
	// runs, across Sync generations (skip-while-running, ADR-0121 §8).
	schedBusy sync.Map
	// eventGates is each loaded plugin's event data-class gate, read from
	// its installed manifest at load (ADR-0153 amendment, ut-docs#4147,
	// event_dataclass.go); absent = eventGateNone. evDenials coalesces the
	// audit rows of withheld events.
	eventGates map[string]eventGate
	evDenials  eventDenialThrottle
}

// onHostState, when set (tests only), sees each event's hostState so a test
// can assert what the event left behind (e.g. no open http:stream handle).
var onHostState func(*hostState)

// exportTimeout is the deadline granted to the export/report event class
// (ut-docs#221) instead of the blanket w.timeout every other ".ask" event
// uses. Gathering real sales/tax/payment data and building an actual export
// file is legitimately slower than a small value-returning hook like
// tax.rate.ask (which keeps its existing 2s timeout, unchanged by this).
const exportTimeout = 30 * time.Second

// importTimeout is the deadline granted to import.requested.ask
// (ut-docs#599, review finding F1): a guest streaming a staged file through
// import_file_read is bounded by DISK throughput, not the small
// value-returning-hook shape exportTimeout was sized for. The one real
// input this card exists for is a 270MB speedy kasse .bkp backup — at the
// ~10MB/s chunked-read throughput measured against the real WASM guest
// fixture in review, that alone is ~27s on fast dev hardware, "far worse
// on Pi-class" (till hardware). exportTimeout (30s) would have made the
// mechanism this card built practically unusable at the size it was built
// for — a guest killed by WithCloseOnContextDone mid-stream, not a clean
// "too large" rejection. A generous fixed floor, not a size-derived one:
// simpler, and the size cap (maxImportFileSize, import_dispatch.go) is
// what actually bounds worst case, not this deadline.
const importTimeout = 5 * time.Minute

// queuedEventWait is how long a non-blocking event (sale.completed,
// stock.adjusted, …) off a plugin's drainer may wait for a call slot
// (ut-docs#3171). On Android/iOS a plugin has one ordinary slot, and an
// export or import holds it for up to exportTimeout / importTimeout; a
// queued event that waited only its own 2 s deadline failed and was never
// retried. Waiting as long as the longest ordinary call lets it through
// once that call ends. Blocking calls keep their deadline-bound wait.
const queuedEventWait = importTimeout

// isExportClassEvent reports whether eventType is in the export/report
// event class that needs exportTimeout rather than the default deadline.
func isExportClassEvent(eventType string) bool {
	return eventType == "export.requested.ask"
}

// isImportClassEvent reports whether eventType is the import dispatch event
// that needs importTimeout rather than the default deadline (ut-docs#599).
func isImportClassEvent(eventType string) bool {
	return eventType == "import.requested.ask"
}

// paymentGateTimeout is the deadline floor for a ".authorize"/".refund"
// event on a net/TCP-permitted plugin (ut-docs#1762) — the family already
// treated as one blocking payment-gate class elsewhere in this file (see
// wasmResultLogLine's own ".ask"/".authorize"/".refund" grouping). This used
// to fall through to the generic netTimeout (10s), but a real chip-and-PIN
// authorization routinely takes longer than that on its own: published
// data puts a typical EMV dip-and-verify at ~7-10s, with an average ~15s
// while the terminal waits on the issuer's answer end to end (US Payments
// Forum / industry sources on EMV transaction speed). Turkey's ÖKC device
// additionally prints the fiscal receipt only after that approval. 30s
// gives real headroom over that worst case (a slow GPRS/cellular link to
// the acquirer) while still bounding a genuinely wedged/malicious guest —
// the same reasoning exportTimeout/importTimeout already apply to their own
// event classes above.
const paymentGateTimeout = 30 * time.Second

// isPaymentGateClassEvent reports whether eventType is a payment
// authorize/refund gate event — see paymentGateTimeout.
func isPaymentGateClassEvent(eventType string) bool {
	return strings.HasSuffix(eventType, ".authorize") || strings.HasSuffix(eventType, ".refund")
}

// pageAskTimeout is the deadline floor of a plugin page (ui.view.ask) and its
// buttons (ui.action.ask) where wazero has no compiler and interprets the
// plugin (Android, iOS; ut-docs#8351): a page that takes a fraction of a
// second on a Pi can take over 2 s on a tablet. Nobody but the person looking
// at that page waits for it: a page never takes the reserved sale-path slot
// (isSalePathEvent), and AskPlugin runs it without the bus lock.
const pageAskTimeout = 5 * time.Second

// isInterpretedPageAsk reports whether eventType is a page ask on a platform
// that interprets plugins.
func (w *WasmRuntime) isInterpretedPageAsk(eventType string) bool {
	return (w.goos == "android" || w.goos == "ios") && (eventType == "ui.view.ask" || eventType == "ui.action.ask")
}

// timeoutWithWait picks the deadline of a core-raised eventType for pluginID:
// the net:* permission widening applies first, then the payment gate, tap,
// export/report, import and page-ask class floors are applied on top (never
// narrowing a wider net timeout). wait is the entry's authorize wait, already read by
// callDeadline (authorizeWait), so one call reads the shop's card wait once.
func (w *WasmRuntime) timeoutWithWait(pluginID, eventType string, wait time.Duration) time.Duration {
	timeout, netPermitted := w.baseTimeout(pluginID)
	// paymentGateTimeout only widens a NET/TCP-PERMITTED plugin's own
	// authorize/refund deadline (ut-docs#1762) — a plugin with neither
	// permission can't reach a card/fiscal device or gateway at all, so an
	// authorize/refund handler there is local logic only and keeps the
	// base w.timeout.
	if netPermitted && isPaymentGateClassEvent(eventType) && timeout < paymentGateTimeout {
		timeout = paymentGateTimeout
	}
	if w.isTapGateEvent(pluginID, eventType) && timeout < TapGateTimeout {
		timeout = TapGateTimeout
	}
	// ut-docs#8740: the entry's authorize wait (what it declared, bounded by
	// the shop's card wait). Like the gate floor above it only widens, and
	// only for a plugin that can reach a machine at all.
	if netPermitted && timeout < wait {
		timeout = wait
	}
	if netPermitted && eventType == FiscalProviderStatusAskEvent && timeout < FiscalStatusTimeout {
		timeout = FiscalStatusTimeout
	}
	if netPermitted && eventType == FiscalRecordAskEvent && timeout < FiscalRecordTimeout {
		timeout = FiscalRecordTimeout
	}
	if netPermitted && eventType == FiscalSignAskEvent && timeout < FiscalSignTimeout {
		timeout = FiscalSignTimeout
	}
	if isExportClassEvent(eventType) && timeout < exportTimeout {
		timeout = exportTimeout
	}
	if isImportClassEvent(eventType) && timeout < importTimeout {
		timeout = importTimeout
	}
	if w.isInterpretedPageAsk(eventType) && timeout < pageAskTimeout {
		timeout = pageAskTimeout
	}
	return timeout
}

// FiscalStatusTimeout is the deadline of the owner's Test, Recover and start
// receipt (fiscal.provider.status.ask) for a signer with a network permission.
// One press can send up to four requests, and a sandbox queue that was idle
// needed more than 3 seconds for one (seen 2026-12-11). The provider names no
// answer time.
const FiscalStatusTimeout = 30 * time.Second

// FiscalRecordTimeout is the longest a signer may take for a record that is not
// a sale (fiscal.record.ask). A day closing took 8.5 to more than 10 seconds
// in the sandbox (ut-docs#9002). The till gives a cash movement less.
const FiscalRecordTimeout = 45 * time.Second

// FiscalSignTimeout is the longest a signer may take for one sale
// (fiscal.sign.ask). It is that long only for a sale behind a day closing
// (ut-docs#9002): the till stops waiting after 10 seconds at every other time,
// and its own limit ends this call too.
const FiscalSignTimeout = 30 * time.Second

// TapGateTimeout is the deadline of a payment.<key>.authorize/.refund
// dispatch of an entry declaring tap: true (ADR-0125 §3d, ut-docs#6455): a
// customer holding a card to a phone, and the cloud round-trips around it,
// outlast the 30 s of a chip-and-PIN terminal. It applies to those entries
// only; every other payment entry keeps its own deadline.
const TapGateTimeout = 120 * time.Second

// isTapGateEvent reports whether eventType is the authorize/refund event of
// one of pluginID's tap entries.
func (w *WasmRuntime) isTapGateEvent(pluginID, eventType string) bool {
	if !isPaymentGateClassEvent(eventType) {
		return false
	}
	rest, ok := strings.CutPrefix(eventType, "payment.")
	if !ok {
		return false
	}
	key := rest[:strings.LastIndex(rest, ".")]
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tapEntries[pluginID][key]
}

// authorizeWait is the authorize wait of the entry eventType belongs to: what
// the entry declared, never more than the shop's card wait (cardWaitLimit).
// 0 when the entry declares none or eventType is not that entry's authorize;
// the setting is then not read at all.
func (w *WasmRuntime) authorizeWait(pluginID, eventType string) time.Duration {
	rest, ok := strings.CutPrefix(eventType, "payment.")
	key, isAuth := strings.CutSuffix(rest, ".authorize")
	if !ok || !isAuth {
		return 0
	}
	w.mu.Lock()
	declared := w.authWait[pluginID][key]
	w.mu.Unlock()
	if declared <= 0 {
		return 0
	}
	return min(declared, w.cardWaitLimit())
}

// cardWaitLimit is how long the shop lets a card machine wait for the
// customer (data.CardWaitMinutesKey, ut-docs#8740): the chosen minutes plus
// the closing margin, 165 s to 285 s, so always inside AuthorizeWaitMin and
// AuthorizeWaitMax. A missing, invalid or unreadable setting is the default;
// the authorize never fails because of it.
func (w *WasmRuntime) cardWaitLimit() time.Duration {
	if w.cardWait != nil {
		if d := w.cardWait(); d >= AuthorizeWaitMin && d <= AuthorizeWaitMax {
			return d
		}
		return data.CardWait("")
	}
	w.mu.Lock()
	db := w.db
	w.mu.Unlock()
	raw := ""
	if db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		raw, _, _ = data.NewSettingsRepo(db).Get(ctx, data.CardWaitMinutesKey) // an error reads as unset
	}
	return data.CardWait(raw)
}

// callDeadline is the deadline of one call of ev, and ev as the plugin gets
// it. For a payment.<key>.authorize whose entry's wait widened the deadline,
// the payload tells the plugin that deadline (AuthorizeWaitField, whole
// seconds; ut-docs#8740). The wait is read ONCE and used for both, so the
// deadline and the value the plugin plans with are the same value for this
// call even when the shop's setting changes while the call is prepared or
// runs. A value that came in with the payload is never believed. Every other
// event is returned untouched.
func (w *WasmRuntime) callDeadline(pluginID string, ev Event) (time.Duration, Event) {
	if strings.HasPrefix(ev.Type, "fiscal.") {
		// A signer's host counts only while the shop has chosen that provider
		// (permission_provider.go), and that choice is made while the plugin
		// is loaded. So its network time is read for every call (ut-docs#8922).
		w.mu.Lock()
		db := w.db
		w.mu.Unlock()
		if db != nil {
			ctx, cancel := context.WithTimeout(context.Background(), networkReadLimit)
			w.refreshNetworkTime(ctx, db, pluginID)
			cancel()
		}
	}
	if ev.Hop > 0 || ev.Scheduled {
		// A plugin-published event (hop > 0, ADR-0121 §3) or a schedule tick
		// (§8) is ordinary work: no event-class floor (payment gate, export,
		// import) and no wait, whatever its name.
		timeout, _ := w.baseTimeout(pluginID)
		return timeout, stampAuthorizeWait(ev, 0)
	}
	wait := w.authorizeWait(pluginID, ev.Type)
	timeout := w.timeoutWithWait(pluginID, ev.Type, wait)
	if wait <= 0 || timeout < wait {
		wait = 0 // not granted (no network permission): nothing is promised
	}
	return timeout, stampAuthorizeWait(ev, wait)
}

// stampAuthorizeWait writes granted (whole seconds) into the payload of a
// payment.<key>.authorize event as AuthorizeWaitField, and takes out a value
// that came in with the payload; granted 0 = none. Other events, and a
// payload that is not an object, are returned untouched.
func stampAuthorizeWait(ev Event, granted time.Duration) Event {
	rest, ok := strings.CutPrefix(ev.Type, "payment.")
	if !ok || !strings.HasSuffix(rest, ".authorize") {
		return ev
	}
	if granted <= 0 && !bytes.Contains(ev.Payload, []byte(AuthorizeWaitField)) {
		return ev
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(ev.Payload, &m); err != nil || m == nil {
		return ev // not an object: nothing to tell, the plugin assumes 30 s
	}
	delete(m, AuthorizeWaitField)
	if granted > 0 {
		m[AuthorizeWaitField] = json.RawMessage(strconv.Itoa(int(granted / time.Second)))
	}
	out, err := json.Marshal(m)
	if err != nil {
		return ev
	}
	ev.Payload = out
	return ev
}

// refreshTapEntries re-reads which active payment entries declare tap: true.
// Sync calls it after every plugin change; a failed read keeps the last good
// set (an entry is never silently downgraded to the short deadline by a
// transient error).
func (w *WasmRuntime) refreshTapEntries(ctx context.Context, db *sql.DB) {
	rows, err := data.NewPluginRepo(db).ListPaymentEntries(ctx)
	if err != nil {
		logging.L().Warnf("wasm: tap entries: %v", err)
		return
	}
	next := map[string]map[string]bool{}
	relay := map[string]bool{}
	waits := map[string]map[string]time.Duration{}
	for _, r := range rows {
		if isRelayEntryConfig(r.ConfigJSON) {
			relay[r.PluginID] = true
		}
		if !IsTapEntryConfig(r.ConfigJSON) {
			if d, ok := AuthorizeWaitFromConfig(r.ConfigJSON); ok {
				if waits[r.PluginID] == nil {
					waits[r.PluginID] = map[string]time.Duration{}
				}
				waits[r.PluginID][r.EntryKey] = d
			}
			continue
		}
		if next[r.PluginID] == nil {
			next[r.PluginID] = map[string]bool{}
		}
		next[r.PluginID][r.EntryKey] = true
	}
	w.mu.Lock()
	w.tapEntries = next
	w.authWait = waits
	w.relayPlugins = relay
	w.mu.Unlock()
}

// isRelayEntryConfig reports a payment entry whose provider is reached
// through the cloud relay (config connect.custody "relay", ADR-0265; card
// 8548): its authorize, refund and pairing views make network round trips
// through the broker, so its plugin gets the network deadlines.
func isRelayEntryConfig(configJSON string) bool {
	if configJSON == "" {
		return false
	}
	var c struct {
		Connect *struct {
			Custody string `json:"custody"`
		} `json:"connect"`
	}
	if json.Unmarshal([]byte(configJSON), &c) != nil || c.Connect == nil {
		return false
	}
	return c.Connect.Custody == "relay"
}

// baseTimeout is pluginID's deadline before any event-class floor: w.timeout,
// or w.netTimeout for a plugin holding net:* or tcp:*.
func (w *WasmRuntime) baseTimeout(pluginID string) (time.Duration, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.hasNet[pluginID] || w.hasTCP[pluginID] || w.relayPlugins[pluginID] {
		return w.netTimeout, true // room for the http_request / tcp_* / relay host calls
	}
	return w.timeout, false
}

// RefreshNetworkTime reads again whether pluginID may use the network. A grant
// or a revoke calls it: Sync reads the permission too, but none runs then. The
// permission is saved already, so the read does not stop with the request.
func (w *WasmRuntime) RefreshNetworkTime(ctx context.Context, db *sql.DB, pluginID string) {
	if w == nil {
		return
	}
	w.refreshNetworkTime(context.WithoutCancel(ctx), db, pluginID)
}

// networkReadLimit bounds the read before a signing call: a database that does
// not answer must not hold a sale. The last known value is used then.
const networkReadLimit = time.Second

func (w *WasmRuntime) refreshNetworkTime(ctx context.Context, db *sql.DB, pluginID string) {
	hasNet, hasTCP, err := networkPermissions(ctx, db, pluginID)
	if err != nil {
		logging.L().Warnf("wasm: network permissions of %s: %v", pluginID, err)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hasNet[pluginID], w.hasTCP[pluginID] = hasNet, hasTCP
}

// networkPermissions reads whether pluginID holds a net: and a tcp: permission.
// On an error the caller keeps the last good values: a working card plugin must
// not fall to the short deadline, which cuts off its next payment.
func networkPermissions(ctx context.Context, db *sql.DB, pluginID string) (hasNet, hasTCP bool, err error) {
	if hasNet, err = pluginHasNetPermission(ctx, db, pluginID); err != nil {
		return false, false, err
	}
	hasTCP, err = pluginHasTCPPermission(ctx, db, pluginID)
	return hasNet, hasTCP, err
}

// NetworkTime reports whether pluginID's calls get the network deadlines.
func (w *WasmRuntime) NetworkTime(pluginID string) bool {
	_, ok := w.baseTimeout(pluginID)
	return ok
}

// wasmMemoryLimitPages caps every plugin instance's linear memory
// (ut-docs#2891). wazero's default is 65536 pages — 4 GiB per instance — so a
// buggy or hostile plugin could OOM a Pi or tablet till mid-sale. 1024 pages
// of 64 KiB = 64 MiB; shipped first-party plugins start at ~45 pages. A
// module whose initial memory exceeds the cap fails to instantiate, and
// memory.grow past it returns -1 inside the guest; the till keeps running.
const wasmMemoryLimitPages = 1024

// Plugin database idle close (ut-docs#3157, #7241): a store unused for
// pluginDBMaxIdle is closed; the sweeper checks every pluginDBIdleSweep.
const (
	pluginDBMaxIdle   = 60 * time.Second
	pluginDBIdleSweep = 60 * time.Second
)

// NewWasmRuntime creates the runtime without a persistent compile cache;
// baseDir is the plugin install root (e.g. ./data/plugins). Production uses
// NewWasmRuntimeWithCache.
func NewWasmRuntime(baseDir string) *WasmRuntime {
	rt := newPluginRuntime(nil)
	drainCtx, drainStop := context.WithCancel(context.Background())
	idleSweep := pluginDBIdleSweep
	if DisableIdleSweepForTest { // ut-docs#8065: no sweeper goroutine per Sync in test binaries
		idleSweep = 0
	}
	return &WasmRuntime{
		rt:          rt,
		modules:     map[string]wazero.CompiledModule{},
		versions:    map[string]string{},
		modRT:       map[string]wazero.Runtime{},
		lastLoad:    map[string]wasmLoadOutcome{},
		warmed:      map[string]bool{},
		timeout:     2 * time.Second,
		idleSweep:   idleSweep,
		idleMaxAge:  pluginDBMaxIdle,
		netTimeout:  10 * time.Second,
		hasNet:      map[string]bool{},
		hasTCP:      map[string]bool{},
		tapEntries:  map[string]map[string]bool{},
		eventGates:  map[string]eventGate{},
		baseDir:     baseDir,
		goos:        goruntime.GOOS,
		calls:       newWasmCallGate(wasmConcurrencyLimits(goruntime.GOOS)),
		publishRate: newPublishRateLimiter(time.Now),
		queueWait:   queuedEventWait,
		drainCtx:    drainCtx,
		drainStop:   drainStop,
	}
}

// startIdleSweep starts this Sync generation's plugin-database sweeper on
// schedCtx: Sync's own CloseIdle runs only on a reload, so a till that never
// reloads would keep a once-used store open forever (ut-docs#7241). It is
// counted in w.wg like the schedule tickers and ends with schedCtx (next Sync
// or Close). Never on the sale path; no lock is held across the close I/O.
func (w *WasmRuntime) startIdleSweep(ctx context.Context) {
	every, maxIdle := w.idleSweep, w.idleMaxAge
	if every <= 0 {
		return
	}
	w.wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("plugins.idleSweep")
		defer w.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				DataManager().CloseIdle(maxIdle)
			}
		}
	}()
}

// Sync loads modules for the given active wasm plugins and subscribes each to
// the trigger_events its own entries declare. Called from Manager.Reload;
// failures are logged, never fatal — checkout must not depend on a plugin.
func (w *WasmRuntime) Sync(ctx context.Context, db *sql.DB) {
	if w == nil {
		return
	}
	// Plugin databases: idle ones are closed, stale pre-upgrade copies and
	// crash leftovers swept (ut-docs#3157). Never on the sale path.
	dm := DataManager()
	dm.CloseIdle(w.idleMaxAge)
	if err := dm.SweepPreUpgrade(30*24*time.Hour, 2); err != nil {
		logging.L().Warnf("wasm sync: sweep pre-upgrade copies: %v", err)
	}
	repo := data.NewPluginRepo(db)
	rows, err := repo.ListInstalledPlugins(ctx)
	if err != nil {
		logging.L().Errorf("wasm sync: list plugins: %v", err)
		return
	}

	// ADR-0169: a cloud-hosted plugin (type `channel`) is listed, never run on
	// a till. Dropping it here keeps it out of the module map, the compile
	// cache warm-up, the event subscriptions and the schedules below.
	rows = withoutCloudHosted(ctx, db, rows)

	w.mu.Lock()
	w.unsubGen++
	gen := w.unsubGen
	drainCtx := w.drainCtx
	// The previous generation's schedule tickers stop here; the ones this
	// Sync allows are started at the end, after the modules have loaded.
	if w.schedStop != nil {
		w.schedStop()
	}
	schedCtx, schedStop := context.WithCancel(drainCtx)
	w.schedStop = schedStop
	w.startIdleSweep(schedCtx)
	w.db = db // host functions resolve storage/permissions through this
	// Drop compiled modules for plugins that are gone/disabled.
	active := map[string]bool{}
	for _, row := range rows {
		if row.Runtime == "wasm" && row.IsActive {
			active[row.ID] = true
		}
	}
	for id, mod := range w.modules {
		if !active[id] {
			_ = mod.Close(context.Background())
			delete(w.modules, id)
			delete(w.versions, id)
			delete(w.modRT, id)
			delete(w.lastLoad, id)
			delete(w.warmed, id)
			if w.cache != nil {
				w.cache.forget(id)
			}
			delete(w.hasNet, id)
			delete(w.hasTCP, id)
			delete(w.eventGates, id)
			w.publishRate.forget(id)
			// A dropped plugin must never leak an open device socket.
			tcpConns.CloseAll(id)
			// ... nor a staged import file — CloseAll here also removes
			// the temp file from disk (ut-docs#599).
			importFiles.CloseAll(id)
			// ... nor a plugin view upload (ut-docs#3793).
			uploads.CloseAll(id)
			// ... nor an open plugin database (ut-docs#3157).
			closePluginData(id)
		}
	}
	for id := range active {
		hasNet, hasTCP, err := networkPermissions(ctx, db, id)
		if err != nil {
			logging.L().Warnf("wasm: network permissions of %s: %v", id, err)
			continue
		}
		w.hasNet[id], w.hasTCP[id] = hasNet, hasTCP
	}
	w.mu.Unlock()
	w.refreshTapEntries(ctx, db)

	// Compile the cache misses concurrently first (ut-docs#3921); the loop
	// below then reads them back from the cache.
	w.warmCompileCache(rows)

	bus := SharedBus(db)
	bus.ResetSubscribers()

	// ut-docs#368: a load failure used to `continue` silently — a joined
	// replica whose plugins row arrived in the snapshot with no file on disk
	// looked healthy while tax silently fell back to base rates. Failures
	// are now tallied, flipped to install_state='broken' (visible on the
	// plugins page and to the tax fail-closed check), and flipped back to
	// 'installed' on a later successful load — self-heal must be visible.
	var loaded, failed []string
	stateChanged := false

	for _, row := range rows {
		if row.Runtime != "wasm" || !row.IsActive {
			continue
		}
		// ut-docs#7238: a plugin whose own database could not be brought to
		// this version after a backup restore (newer than the code, failed
		// or unreadable migration) is held: never loaded against a schema
		// it does not expect, its data left as restored. Same visible state
		// as any load failure (install_state 'broken'); a successful install
		// or upgrade releases the hold and markHealed flips the row back.
		if reason, held := restoreHeld(row.ID); held {
			logging.L().Errorf("wasm load: %s", restoreHoldLogLine(row.ID, row.Version, reason))
			failed = append(failed, row.ID)
			if markBroken(ctx, repo, row) {
				stateChanged = true
			}
			continue
		}
		// ADR-0153 amendment (ut-docs#4147): whether the plugin declares
		// ai.agent decides whether its events are checked against its
		// ai.send.* grants. Read once here, before the module is (re)loaded,
		// so no event reaches a new module ungated and the delivery path
		// reads nothing for a plugin without ai.agent. A manifest that
		// cannot be read leaves core unable to tell whether the plugin is an
		// AI agent, and the view path already refuses it every view_query:
		// treat it like a load failure (ut-docs#2280/#2304 precedent) —
		// mark broken, log, don't count it loaded — and record the gate as
		// unreadable so an already-compiled module from an earlier sync
		// (UI asks and jobs reach it directly) is refused every event too.
		gate, gateErr := installedEventGate(ctx, db, row.ID)
		w.mu.Lock()
		w.eventGates[row.ID] = gate
		w.mu.Unlock()
		if gateErr != nil {
			logging.L().Errorf("wasm load %s: read installed manifest: %v", row.ID, gateErr)
			failed = append(failed, row.ID)
			if markBroken(ctx, repo, row) {
				stateChanged = true
			}
			continue
		}
		modPath := w.ModulePath(row.ID, row.Version, row.Entrypoint)
		// Background, never Sync's ctx: a cancelled or expired Sync must not
		// abort a compile and mark a healthy plugin broken (ut-docs#7682).
		if err := w.load(context.Background(), row.ID, row.Version, modPath); err != nil {
			logging.L().Errorf("wasm load %s: %v", row.ID, err)
			failed = append(failed, row.ID)
			if markBroken(ctx, repo, row) {
				stateChanged = true
			}
			continue
		}
		// ut-docs#2280: a ListPluginHookEvents error used to be folded into
		// the same "continue" as "this plugin genuinely has no hooks" —
		// the module above still counted as loaded, but ended up with ZERO
		// registered event subscriptions. That reopens the exact fail-open
		// ut-docs#2278 closed one layer up: a blocking payment gate
		// (blockingPaymentEventDispatch) treats "no subscribers"
		// as "nothing to check, proceed," so an active payment plugin with
		// no subscriptions due to a transient DB error let a sale/refund
		// proceed with no plugin consulted and no error anywhere. Treat
		// this exactly like a load failure — mark broken, log it, don't
		// register the plugin as loaded — rather than treat "the lookup
		// failed" as "there was nothing to look up."
		events, err := repo.ListPluginHookEvents(ctx, row.ID)
		if err != nil {
			logging.L().Errorf("wasm load %s: list hook events: %v", row.ID, err)
			failed = append(failed, row.ID)
			if markBroken(ctx, repo, row) {
				stateChanged = true
			}
			continue
		}
		if len(events) > 0 {
			// Authorization events run BLOCKING: the tender waits for the
			// verdict (docs: wasm-runtime.md payment authorization). ".ask"
			// events are the generic value-returning hook (EventBus.Ask) — also
			// blocking, since the caller is waiting on the plugin's answer.
			// ".refund" events block the same way: a refund's payment leg
			// (blockingPaymentEventWithResponse in internal/pages/refund_page.go)
			// waits on the plugin's decline/approve answer before letting the
			// refund proceed (ut-docs#434).
			for _, evName := range events {
				// ut-docs#6566: payment.<key>.readers, the card reader registry's
				// read-only state op, is awaited by the reader picker.
				if strings.HasSuffix(evName, ".authorize") || strings.HasSuffix(evName, ".ask") || strings.HasSuffix(evName, ".refund") ||
					(strings.HasPrefix(evName, "payment.") && strings.HasSuffix(evName, ".readers")) || isPaymentSeamEvent(evName) {
					bus.SetEventMode(evName, Blocking)
				}
			}
			pluginID := row.ID
			handle := func(hctx context.Context, ev Event) (json.RawMessage, error) {
				w.mu.Lock()
				stale := gen != w.unsubGen
				w.mu.Unlock()
				if stale {
					return nil, nil
				}
				resp, err := w.HandleEvent(hctx, pluginID, ev)
				if err != nil {
					logEventErr("wasm %s handling %s: %v", err, pluginID, ev.Type)
					return nil, err
				}
				return resp, nil
			}
			// The handler runs synchronously for Blocking events; for the default
			// non-blocking mode events land on the channel, so drain it too.
			ch, err := bus.SubscribeWithHandler(ctx, pluginID, events, handle)
			if err != nil {
				// ut-docs#2304: this used to be a bare `continue` reached
				// AFTER the plugin was already counted `loaded` (and healed)
				// below — a subscribe-time DB error (HasActiveHook, reading
				// the same plugin_hooks table ListPluginHookEvents just read
				// successfully) left the plugin marked 'installed' with zero
				// registered subscriptions: the identical silent fail-open
				// ut-docs#2280 closed one step earlier in this same loop,
				// just reached through the subscribe call instead. Treat it
				// identically — mark broken, log, and do not count this
				// plugin as loaded.
				logging.L().Errorf("wasm subscribe %s: %v", pluginID, err)
				failed = append(failed, row.ID)
				if markBroken(ctx, repo, row) {
					stateChanged = true
				}
				continue
			}
			// Channel events are non-blocking: nobody waits on the answer,
			// so they queue for a slot instead of failing at their own
			// deadline behind a long export/import (ut-docs#3171).
			// An event admitted after a resync runs on the current module
			// (re-read after admission); the stale check is pre-wait only.
			// Slot release wakes every waiter, so back-to-back blocking
			// calls can outrun the drainer until queueWait — bounded.
			queued := func(ev Event) {
				if drainCtx.Err() != nil {
					return // shutting down: events still buffered are discarded
				}
				w.mu.Lock()
				stale := gen != w.unsubGen
				w.mu.Unlock()
				if stale {
					return
				}
				if _, err := w.handleQueuedEvent(drainCtx, pluginID, ev); err != nil {
					logEventErr("wasm %s handling %s: %v", err, pluginID, ev.Type)
				}
			}
			w.wg.Add(1)
			go func() {
				defer logging.RecoverAndLog("plugins.wasmEventQueue")
				defer w.wg.Done()
				for ev := range ch {
					queued(ev)
				}
			}()
			logging.L().Infof("wasm plugin %s loaded, handling %v", pluginID, events)
		}
		loaded = append(loaded, row.ID)
		if row.InstallState == data.PluginStateBroken {
			if markHealed(ctx, repo, row) {
				stateChanged = true
			}
		}
	}

	// Keep the compile cache to the installed plugins' entries
	// (ut-docs#3912): a disabled plugin keeps its entry, so re-enabling it
	// on a Pi does not recompile; an uninstall drops it.
	// On a query error the prune is skipped: it must never guess.
	if ids, err := repo.ListWasmPluginIDs(ctx); err != nil {
		logging.L().Errorf("wasm compile cache: list plugins, prune skipped: %v", err)
	} else {
		installed := make(map[string]bool, len(ids))
		for _, id := range ids {
			installed[id] = true
		}
		w.mu.Lock()
		if w.cache != nil {
			w.cache.prune(installed)
		}
		w.mu.Unlock()
	}

	// Schedule tickers (ADR-0121 §8, ut-docs#3161): only for plugins whose
	// module loaded and subscribed above.
	w.startSchedules(ctx, schedCtx, gen, db, loaded)

	if stateChanged {
		// Install-state flips change what cached ".ask" answers (and the
		// tax fail-closed broken check, tax_hook.go) may assume — bump AFTER
		// the DB writes so no caller can cache pre-flip state under the
		// post-flip generation.
		bus.BumpGeneration()
	}
	if len(failed) > 0 {
		// Recovery differs by provenance (ut-docs#368 round-2 review): a
		// marketplace-installed plugin (it has an install-status record,
		// keyed by listing) is re-fetched automatically by the multi-till
		// sync loop, while a file-imported one has NO listing to re-fetch
		// from and stays broken until someone re-imports the plugin file on
		// THIS till — the tally must say which is which, not promise
		// self-heal for both.
		selfHeal, reimport := partitionBrokenByRecovery(ctx, db, failed)
		note := ""
		if len(selfHeal) > 0 {
			note += fmt.Sprintf("; %v will be re-fetched from the marketplace automatically by the sync loop", selfHeal)
		}
		if len(reimport) > 0 {
			// Number-agnostic phrasing: the slice may hold one ID or several,
			// so no bare plural verb ("have") that reads wrong for one.
			note += fmt.Sprintf("; %v: no marketplace listing to re-fetch from (file import) — re-import the plugin file on this till to recover", reimport)
		}
		logging.L().Errorf("wasm sync: %d plugins loaded, %d failed %v — failed plugins are marked 'broken' until their files are restored%s",
			len(loaded), len(failed), failed, note)
	} else if len(loaded) > 0 {
		logging.L().Infof("wasm sync: %d plugins loaded (0 failed)", len(loaded))
	}
}

// markBroken flips a wasm plugin whose module failed to load — or whose
// module loaded but couldn't be wired up with its event subscriptions,
// whether the failure is in listing its hooks (ut-docs#2280) or in the
// subsequent subscribe call itself (ut-docs#2304) — to install_state='broken'
// (ut-docs#368). It deliberately
// does NOT touch the plugin's install-status record: that record's State
// tracks the INSTALL lifecycle (Requested/Downloading/Installing/Active/
// Failed — Failed means "the install attempt itself failed", and the store
// page renders it as not-installed with a retry affordance), while a
// plugin that installed fine and later broke at LOAD time is still
// installed. Demoting the record to Failed also broke
// convergePluginSet's prune loop (sync_admin.go),
// which only prunes Active records — a broken plugin removed on the primary
// became permanently un-uninstallable on its replicas (round-2 review
// BLOCKER). plugins.install_state='broken' is the single source of truth
// for the broken condition: the plugins-page chip and the tax fail-closed
// check (HasBrokenActivePluginForEvent) both read it directly. Reports
// whether any state actually changed (an already-broken plugin is left
// alone).
func markBroken(ctx context.Context, repo *data.PluginRepo, row data.InstalledPluginRow) bool {
	if row.InstallState == data.PluginStateBroken {
		return false
	}
	if err := repo.UpdatePluginInstallState(ctx, row.ID, data.PluginStateBroken); err != nil {
		logging.L().Errorf("wasm sync: mark %s broken: %v", row.ID, err)
		return false
	}
	return true
}

// markHealed is markBroken's inverse: a previously-broken plugin whose
// module just loaded flips back to 'installed' — recovery must be as
// visible as the failure was. Like markBroken, it leaves the install-status
// record alone (markBroken never changed it).
func markHealed(ctx context.Context, repo *data.PluginRepo, row data.InstalledPluginRow) bool {
	if err := repo.UpdatePluginInstallState(ctx, row.ID, data.PluginStateInstalled); err != nil {
		logging.L().Errorf("wasm sync: heal %s: %v", row.ID, err)
		return false
	}
	logging.L().Infof("wasm sync: %s recovered — its module loaded again, install_state flipped back to 'installed'", row.ID)
	return true
}

// partitionBrokenByRecovery splits the failed plugin IDs by how they can
// recover: a plugin with an install-status record (marketplace install,
// keyed by listing) is re-fetched automatically by the sync loop; one
// without (file import) has no listing to re-fetch from and needs a manual
// re-import on this till. On a read error everything is reported in the
// self-heal bucket — the common case — rather than wrongly telling an
// operator to re-import a store plugin.
func partitionBrokenByRecovery(ctx context.Context, db *sql.DB, failed []string) (selfHeal, reimport []string) {
	records, err := NewInstallStatusStore(db).List(ctx)
	if err != nil {
		logging.L().Errorf("wasm sync: list install-status records: %v", err)
		return failed, nil
	}
	listed := map[string]bool{}
	for _, rec := range records {
		if rec.PluginID != "" {
			listed[rec.PluginID] = true
		}
	}
	for _, id := range failed {
		if listed[id] {
			selfHeal = append(selfHeal, id)
		} else {
			reimport = append(reimport, id)
		}
	}
	return selfHeal, reimport
}

// Close stops the per-plugin event-channel drainer goroutines Sync started —
// their channels are only ever closed by EventBus.ResetSubscribers, which
// nothing called at process shutdown before ut-docs#380, leaving each drainer
// blocked forever on `range ch` — and waits (bounded by ctx) for them to
// exit. In production SubscribeWithHandler/ResetSubscribers on the shared bus
// are used only by Sync, so resetting here is safe. A wedged drainer must not
// hang shutdown forever: on ctx expiry this logs loudly and returns anyway.
func (w *WasmRuntime) Close(ctx context.Context) {
	if w == nil {
		return
	}
	w.mu.Lock()
	db := w.db
	// A drainer queued for a call slot (ut-docs#3171) stops waiting now; a
	// later Sync starts its drainers on a fresh context.
	if w.drainStop != nil {
		w.drainStop()
	}
	w.drainCtx, w.drainStop = context.WithCancel(context.Background())
	// Schedule tickers are children of the old drainCtx, so they stop
	// already; cancel explicitly so the intent survives a refactor.
	if w.schedStop != nil {
		w.schedStop()
		w.schedStop = nil
	}
	w.mu.Unlock()
	if db != nil {
		SharedBus(db).ResetSubscribers() // closes every open channel — drainers exit
	}
	closeAllPluginData()

	done := make(chan struct{})
	go func() {
		defer logging.RecoverAndLog("plugins.wasmCloseWait")
		defer close(done)
		w.wg.Wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		// The internal wg.Wait goroutine is intentionally leaked — it only
		// blocks on Wait and exits whenever the wedged drainer eventually does.
		logging.L().Errorf("shutdown: wasm event drainer goroutines still running when shutdown context expired — continuing anyway")
	}
}

func (w *WasmRuntime) load(ctx context.Context, pluginID, version, path string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Same version already compiled → keep it. A DIFFERENT version means
	// the plugin was updated: recompile, or the till keeps running the old
	// code until restart (bug found live on the 1.0.0→1.1.0 update).
	if _, ok := w.modules[pluginID]; ok && w.versions[pluginID] == version {
		return nil
	}
	// The parallel pass's mark applies to this load only, whatever happens.
	warmed := w.warmed[pluginID]
	delete(w.warmed, pluginID)
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read module: %w", err)
	}
	// ADR-0194 (App Store channel): only a bundled plugin whose bytes match
	// the compiled-in lock is ever compiled. The check is on raw, the very
	// bytes compiled below, so there is no gap between verify and load. A
	// wasm row that landed any other way (join snapshot, restored DB) fails
	// here like any load failure: Sync marks it 'broken', which is what the
	// tax and fiscal fail-closed checks read (ut-docs#368).
	if !codeLoadAllowed(pluginID, version, path, raw) {
		return fmt.Errorf("%w: %s is not a bundled plugin", ErrCodePluginRefused, pluginID)
	}
	start := time.Now()
	compiled, rt, outcome, err := w.compile(ctx, pluginID, version, raw)
	if outcome == wasmLoadCacheHit && warmed {
		outcome = wasmLoadCompiledParallel
	}
	if err != nil {
		return fmt.Errorf("compile module: %w", err)
	}
	logging.L().Infof("wasm load %s@%s: %s in %s", pluginID, version, outcome, time.Since(start).Round(time.Millisecond))
	if old, ok := w.modules[pluginID]; ok {
		_ = old.Close(context.Background())
		// ut-docs#606 item 2: Sync's own module-drop loop only force-closes
		// TCP handles for a plugin that went inactive (!active[id]) — an
		// updated-but-still-active plugin reaches this branch instead, and
		// until now its OLD compiled module's open sockets were never
		// force-closed, leaking (bounded at maxTCPHandlesPerPlugin) until the
		// plugin was next disabled or the process exited. A version bump
		// recompiles the module fresh, so the old module's handles are
		// meaningless to it regardless — close them here, at the one place
		// that actually knows a reload (not just a drop) just happened.
		tcpConns.CloseAll(pluginID)
		// Staged plugin view uploads belong to the old module's asks and
		// jobs too (ut-docs#3793).
		uploads.CloseAll(pluginID)
		// The plugin's database handle is dropped too; the next call
		// reopens the file (ut-docs#3157).
		closePluginData(pluginID)
	}
	w.modules[pluginID] = compiled
	w.versions[pluginID] = version
	w.modRT[pluginID] = rt
	w.lastLoad[pluginID] = outcome
	return nil
}

// HandleEvent runs one event through the plugin's module: fresh instance,
// event JSON on stdin, deadline-bound, stdout/stderr captured. The plugin's
// trimmed stdout is returned as-is — most handlers write nothing (or plain
// log text, which the caller happens to have already logged too); an "ask"
// style handler (EventBus.Ask) writes its JSON answer here instead, and
// interpreting that JSON is entirely up to that caller, not this generic
// runtime.
func (w *WasmRuntime) HandleEvent(ctx context.Context, pluginID string, ev Event) (json.RawMessage, error) {
	return w.handleEvent(ctx, pluginID, ev, 0)
}

// handleQueuedEvent is HandleEvent for a non-blocking event off a plugin's
// drainer (ut-docs#3171): it waits up to w.queueWait for a call slot, and
// the event's own deadline starts only once it is admitted.
func (w *WasmRuntime) handleQueuedEvent(ctx context.Context, pluginID string, ev Event) (json.RawMessage, error) {
	return w.handleEvent(ctx, pluginID, ev, w.queueWait)
}

// ErrModuleNotLoaded: the plugin has no compiled module in this runtime (not
// loaded yet, disabled, broken or held). Callers test it with errors.Is,
// never by its text (ut-docs#7241).
var ErrModuleNotLoaded = errors.New("module not loaded")

// ErrNoCallSlot: the call waited for a free slot until its deadline, so the
// plugin never ran and nothing can have been saved (ut-docs#8351).
var ErrNoCallSlot = errors.New("no free call slot")

// IsPassingCallError reports whether err from a plugin call is a state of
// the runtime that passes rather than the plugin's own failure: the call had
// no free slot or ran out of time (the context's error, or the guest killed
// at its deadline), or the module was dropped or replaced by a Sync (an
// update). A caller that may ask again (a cloud plugin_event, independent
// review 2026-12-23 A) treats such a call as not answered yet.
func IsPassingCallError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, ErrModuleNotLoaded) {
		return true
	}
	var exit *sys.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case sys.ExitCodeDeadlineExceeded, sys.ExitCodeContextCanceled:
			return true
		}
	}
	return false
}

// handleEvent runs ev. queueWait == 0: waiting for a slot counts against
// the call's own deadline. queueWait > 0: the slot wait is bounded by
// queueWait instead and the deadline starts after admission.
func (w *WasmRuntime) handleEvent(ctx context.Context, pluginID string, ev Event, queueWait time.Duration) (json.RawMessage, error) {
	w.mu.Lock()
	_, ok := w.modules[pluginID]
	w.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrModuleNotLoaded, pluginID)
	}
	// ADR-0153 amendment (ut-docs#4147): an ai.agent plugin gets the event
	// only with every data class it carries granted — before a call slot is
	// taken or the guest instantiated. An error, never a nil answer.
	if err := w.checkEventDataClasses(ctx, pluginID, ev); err != nil {
		return nil, err
	}
	timeout, ev := w.callDeadline(pluginID, ev)
	salePath := isSalePathCall(ev) // a published event (hop > 0) never is
	answerCap := answerCapFor(ev.Type)
	job, isJob := JobFrom(ctx)
	if isJob {
		// A job (ADR-0121 §8, wasm_job.go): its own deadline, never the
		// reserved sale-path slot, and a view-document answer cap.
		timeout = job.deadline()
		salePath = false
		answerCap = maxUIAnswerBytes
	}

	input := map[string]any{
		"id":        ev.ID,
		"type":      ev.Type,
		"timestamp": ev.Timestamp.UTC().Format(time.RFC3339),
		"payload":   json.RawMessage(ev.Payload),
	}
	if ev.Hop > 0 {
		input["hop"] = ev.Hop // core events (hop 0) keep their exact shape
	}
	in, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("encode event: %w", err)
	}

	var release func()
	var cctx context.Context
	var cancel context.CancelFunc
	if queueWait > 0 {
		qctx, qcancel := context.WithTimeout(ctx, queueWait)
		release, err = w.calls.acquire(qctx, pluginID, salePath)
		qcancel()
		if err != nil {
			return nil, fmt.Errorf("wasm handler: %s had no free call slot within %s: %w", pluginID, queueWait, err)
		}
		// ctx (the drainers' context) ends the wait only: an admitted
		// event runs to its own deadline, so Close's grace window still
		// lets it finish (ut-docs#380).
		cctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), timeout)
	} else {
		cctx, cancel = context.WithTimeout(ctx, timeout)
		// Waiting for a slot counts against the call's own deadline, so a
		// saturated plugin fails the call instead of queueing forever.
		release, err = w.calls.acquire(cctx, pluginID, salePath)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("wasm handler: %s has too many calls in flight: %w: %w", pluginID, ErrNoCallSlot, err)
		}
	}
	defer cancel()
	defer release()
	// Re-read after admission: a long queue wait can outlive a Sync that
	// dropped or replaced the module.
	w.mu.Lock()
	compiled, ok := w.modules[pluginID]
	rt := w.rt
	if r, has := w.modRT[pluginID]; has {
		rt = r
	}
	db := w.db
	w.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrModuleNotLoaded, pluginID)
	}
	// Host functions ("ut" module) resolve the caller through this state.
	hs := &hostState{pluginID: pluginID, db: db, httpClient: w.httpClient, hop: ev.Hop, publishRate: w.publishRate}
	if isPaymentGateClassEvent(ev.Type) {
		hs.gateDeadline = time.Now().Add(timeout)
		// A binding counts only on a core-raised gate event of its own kind.
		if b, ok := paybroker.BindingFrom(ctx); ok && ev.Hop == 0 && !ev.Scheduled &&
			((b.Kind == paybroker.BindAuthorize && strings.HasSuffix(ev.Type, ".authorize")) ||
				(b.Kind == paybroker.BindRefund && strings.HasSuffix(ev.Type, ".refund"))) {
			hs.binding, hs.bound = b, true
		}
		// ut-docs#6455 G-4: only the plugin's own tap:true entry may use
		// tap_to_pay_request, never another entry of the same plugin.
		hs.tapEntry = w.isTapGateEvent(pluginID, ev.Type)
	}
	if isJob {
		hs.jobProgress = job.Progress
	}
	// A PIN approval (G3) counts only on a core-raised (hop 0) action ask.
	if a, ok := ConnectApprovalFrom(ctx); ok && ev.Hop == 0 && !ev.Scheduled && !isJob && ev.Type == "ui.action.ask" {
		hs.connectApproval, hs.connectApproved = a, true
	}
	hs.operator, hs.operatorLive = askOperatorFor(ctx, ev, isJob)
	hs.importRows = importRowSinkFor(ctx, ev, isJob, pluginID)
	// A file-rows run is sandboxed (ADR-0164 §2): only the file, the rows
	// and log act; stateFrom refuses the rest.
	hs.fileImport = hs.importRows != nil && hs.importRows.file
	hs.operatorReadOnly = hs.operator != nil && AskReadOnlyFrom(ctx)
	// http:stream handles never outlive the event (ADR-0121 §3): closed
	// however the guest ends — success, error, deadline or trap.
	defer hs.streams.closeAll()
	// So do blob handles; an uncommitted put leaves nothing behind.
	defer hs.blobs.closeAll()
	// And item image handles (ADR-0121 R1).
	defer hs.itemImages.closeAll()
	// Import databases never outlive the event; a live store that was used
	// gets a PASSIVE checkpoint so the WAL stays small (ut-docs#3157).
	defer hs.dbev.finish(pluginID)
	// event_publish delivery is asynchronous (ADR-0121 §3): what the guest
	// published is enqueued only now that the instance has exited, however
	// it ended — the host already answered 0 for each event. The call slot
	// is released first (release is idempotent), so the flush's audit
	// writes never hold one.
	defer func() {
		release()
		w.flushPublished(ctx, db, hs)
	}()
	if onHostState != nil {
		onHostState(hs)
	}
	cctx = withHostState(cctx, hs)

	var stderr bytes.Buffer
	stdout := &cappedBuffer{max: answerCap}
	cfg := wazero.NewModuleConfig().
		WithName(""). // anonymous: parallel instantiations must not collide
		WithStdin(bytes.NewReader(in)).
		WithStdout(stdout).
		WithStderr(&stderr).
		WithArgs("plugin.wasm", ev.Type).
		// Real wall and monotonic clocks for WASI clock_time_get (ADR-0121
		// §3, ut-docs#3159). Without these, wazero hands the guest a fake
		// fixed epoch (2022-01-01), which silently defeats every token-expiry
		// check a plugin makes. Pure .ask hooks still must not use time —
		// enforced by review and contract tests, not here. Real nanosleep
		// too: with real clocks but wazero's no-op sleep, a guest
		// time.Sleep would busy-spin a CPU core until the deadline passed.
		WithSysWalltime().
		WithSysNanotime().
		WithSysNanosleep().
		// Real entropy for WASI random_get (ut-docs#7280). wazero's default is
		// a deterministic source: every fresh instance drew the same bytes, so
		// guest ids, tokens and nonces collided across events.
		WithRandSource(rand.Reader)

	_, runErr := rt.InstantiateModule(cctx, compiled, cfg)
	if out := strings.TrimSpace(stderr.String()); out != "" {
		logging.L().Infof("[wasm:%s] %s", pluginID, out)
	}
	if runErr != nil {
		// A WASI command exiting 0 surfaces as ExitError(0) — that's success.
		if exitErr, isExit := runErr.(*sys.ExitError); isExit && exitErr.ExitCode() == 0 {
			runErr = nil
		}
	}
	if stdout.over {
		// Checked before runErr: a refused write usually also makes the
		// guest exit non-zero, and the cap is the real reason.
		return nil, fmt.Errorf("wasm handler: %s answer to %s exceeds %d bytes", pluginID, ev.Type, stdout.max)
	}
	if runErr != nil {
		runErr = markGateKill(ev.Type, cctx.Err(), runErr)
		runErr = markGateCrash(ev.Type, runErr, strings.TrimSpace(stdout.buf.String()) != "")
		// ut-docs#6600: a payment authorize that exits non-zero may still have
		// printed a decline_code (outcome_unknown: the card may have been
		// charged). Keep the stdout on the error so core can tell that apart
		// from a plain decline; the line is logged through the same redaction.
		var exitErr *sys.ExitError
		if (strings.HasSuffix(ev.Type, ".authorize") || strings.HasSuffix(ev.Type, ".refund")) && errors.As(runErr, &exitErr) {
			if out := strings.TrimSpace(stdout.buf.String()); out != "" {
				logging.L().Infof("%s", wasmResultLogLine(pluginID, ev.Type, out))
				return nil, &HandlerExitError{Code: int(exitErr.ExitCode()), Stdout: json.RawMessage(out), err: runErr}
			}
		}
		return nil, fmt.Errorf("wasm handler: %w", runErr)
	}
	out := strings.TrimSpace(stdout.buf.String())
	if out != "" {
		logging.L().Infof("%s", wasmResultLogLine(pluginID, ev.Type, out))
	}
	return json.RawMessage(out), nil
}

// ErrHandlerKilled marks a payment gate handler that was stopped at its
// deadline (or cancelled) before it answered: the money outcome is UNKNOWN
// (the provider may hold a live request), never a decline. Review T1 2026-12-17.
var ErrHandlerKilled = errors.New("wasm handler killed before it answered")

// markGateKill wraps runErr with ErrHandlerKilled when a payment authorize or
// refund handler ended because its context ended.
func markGateKill(eventType string, ctxErr, runErr error) error {
	if ctxErr == nil || !isPaymentGateClassEvent(eventType) {
		return runErr
	}
	return fmt.Errorf("%w: %w", ErrHandlerKilled, runErr)
}

// ErrHandlerCrashed marks a payment gate handler that ended without deciding: a
// WASM trap, or a Go panic (exit code 2 and no answer). It may have reached the
// provider first, so the money outcome is UNKNOWN, never a decline.
var ErrHandlerCrashed = errors.New("wasm handler crashed before it answered")

// goPanicExitCode is what the Go runtime exits with after a panic.
const goPanicExitCode = 2

// markGateCrash wraps runErr with ErrHandlerCrashed when a payment authorize or
// refund handler trapped or panicked. A silent exit with another code stays the
// plain refusal the contract always allowed.
func markGateCrash(eventType string, runErr error, answered bool) error {
	if !isPaymentGateClassEvent(eventType) || errors.Is(runErr, ErrHandlerKilled) {
		return runErr
	}
	var exitErr *sys.ExitError
	if errors.As(runErr, &exitErr) && (answered || exitErr.ExitCode() != goPanicExitCode) {
		return runErr
	}
	return fmt.Errorf("%w: %w", ErrHandlerCrashed, runErr)
}

// HandlerExitError is a wasm handler that exited non-zero after printing an
// answer (ut-docs#6600, #6647). Only produced for ".authorize" and ".refund" events, where the
// stdout carries a decline_code core must read.
type HandlerExitError struct {
	Code   int
	Stdout json.RawMessage
	err    error
}

func (e *HandlerExitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("wasm handler: exit code %d", e.Code)
	}
	return "wasm handler: " + e.err.Error()
}
func (e *HandlerExitError) Unwrap() error { return e.err }

// DeclineCode is the stdout's decline_code, "" when absent or not JSON.
func (e *HandlerExitError) DeclineCode() string {
	var v struct {
		DeclineCode string `json:"decline_code"`
	}
	if json.Unmarshal(e.Stdout, &v) != nil {
		return ""
	}
	return v.DeclineCode
}

// NotCharged is the stdout's not_charged: the provider confirmed that no try of
// this request id took money. Only a JSON true counts, and never beside
// outcome_unknown.
func (e *HandlerExitError) NotCharged() bool {
	var v struct {
		DeclineCode string `json:"decline_code"`
		NotCharged  bool   `json:"not_charged"`
	}
	return json.Unmarshal(e.Stdout, &v) == nil && v.NotCharged && v.DeclineCode != "outcome_unknown"
}

// maxUIAnswerBytes caps a ui.* answer (ui.view.ask / ui.action.ask, a view
// document, ADR-0121 §7, ut-docs#3160). The renderer refuses a document
// over 256 KiB anyway; this bound stops a plugin growing the host's memory
// before that check runs.
const maxUIAnswerBytes = 1 << 20

// answerCapFor returns the stdout cap for eventType; 0 = unbounded. Only
// ui.* asks are capped today: an export answer (content_b64) can carry a
// whole dataset, so a global cap needs its own card.
func answerCapFor(eventType string) int {
	if strings.HasPrefix(eventType, "ui.") {
		return maxUIAnswerBytes
	}
	return 0
}

// cappedBuffer is a guest stdout that refuses writes past max (0 =
// unbounded) and remembers that it did.
type cappedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.max > 0 && (c.over || c.buf.Len()+len(p) > c.max) {
		c.over = true
		return 0, fmt.Errorf("stdout exceeds %d bytes", c.max)
	}
	return c.buf.Write(p)
}

// wasmResultLogLine builds the exact line logged for a handler's stdout
// result. Non-".ask"/".authorize"/".refund" events (e.g. sale.completed)
// keep the original, unredacted format — out of scope for ut-docs#202.
// ".ask" events (the generic value-returning hook, EventBus.Ask) go through
// safeAskResultForLog: export.requested.ask can answer with a full
// exported dataset (base64 in content_b64), and that must never reach the
// log verbatim ("no secrets in logs", GDPR-adjacent given the
// customer-erasure endpoint sits right next to the export one).
// ".authorize" events (ut-docs#245) get the same treatment: payment
// authorization plugins answer these (PublishAuthorize/Blocking hooks —
// see Sync's ".authorize"/".ask" branch above), and their responses are
// arguably the most credential-adjacent plugin output in the system —
// transaction/auth tokens, card-present metadata, depending on the
// integration. ".refund" events (ut-docs#385) are the same blocking,
// value-returning hook shape published by blockingPaymentEventWithResponse
// (refund_page.go) for a refund's payment leg — a refund plugin's response
// is just as likely to carry a gateway transaction token as an authorize
// response, so it goes through the identical redaction path.
// fiscal.sign.start (ADR-0077 D1, ut-docs#1519, review finding) is checked
// by exact name, not by suffix: it is the first value-returning
// EventBus.Ask hook whose event key deliberately does NOT end in
// ".ask"/".authorize"/".refund" — that's the load-bearing compatibility
// choice ADR-0077 D1 makes (see FiscalSignStartEvent's own doc comment) —
// so the suffix check alone would silently let its answer (a
// signer-controlled tx_id string, persisted and later echoed into every
// fiscal.sign.ask request for the sale) bypass the redaction/size
// discipline every other value-returning hook gets.
//
// fiscal.export.ask answers with the headers of a request, the account's access
// token among them (ut-docs#8977): only the size is logged.
func wasmResultLogLine(pluginID, eventType, out string) string {
	if eventType == FiscalExportAskEvent {
		return fmt.Sprintf("[wasm:%s] result (%s, %d bytes)", pluginID, eventType, len(out))
	}
	if !strings.HasSuffix(eventType, ".ask") && !strings.HasSuffix(eventType, ".authorize") && !strings.HasSuffix(eventType, ".refund") &&
		eventType != FiscalSignStartEvent && !isPaymentSeamEvent(eventType) {
		return fmt.Sprintf("[wasm:%s] result: %s", pluginID, out)
	}
	return fmt.Sprintf("[wasm:%s] result (%s, %d bytes): %s", pluginID, eventType, len(out), safeAskResultForLog(out))
}

// maxAskFieldBytes caps how much of a single JSON field's raw value in an
// ".ask" response reaches the log before safeAskResultForLog replaces it
// with a size-only placeholder. A handler like tax.rate.ask answers with a
// couple of small fields and is never affected.
const maxAskFieldBytes = 200

// maxAskLogBytes bounds the final logged line for an ".ask" result, after
// per-field redaction: covers a non-object/malformed answer, and a
// well-formed object that stays under maxAskFieldBytes on every individual
// field but sums well past anything useful for debugging (many small
// fields, or one very long key).
const maxAskLogBytes = 500

// looksLikeSensitiveFieldName reports whether key conventionally names a
// base64-encoded blob or a credential-shaped value — export.requested.ask's
// content_b64, or a payment-authorize response's auth token/secret, and any
// future field following the same naming — redacted regardless of size.
// Byte-size alone doesn't catch every risk here: a SMALL export can still
// carry real customer PII (e.g. a name/email on one receipt line), and a
// SMALL token is exactly as much of a credential as a long one, so both are
// name-matched rather than relying on the size cap alone (ut-docs#202,
// widened for ".authorize" responses by ut-docs#245).
//
// ADR-0082 (ut-docs#1739) widened the list with the plugin-settings
// credential markers (password/passwd/api_key/apikey/auth_value/private_key
// — the same substrings secrets.IsSecretSettingKey seals on) so a plugin
// that echoes one of its own settings into an ask/authorize answer (e.g.
// {"<provider>_api_key": "..."}) is redacted by name. Deliberately NOT the
// heuristic's bare "key"/"_key" suffix rule: `key` is an ordinary field
// name in hook answers (payment.<key>, menu keys) and redacting it would
// blind the log for no credential gain. A value that carries the
// secrets.Prefix is redacted regardless of its field name — see redactField.
func looksLikeSensitiveFieldName(key string) bool {
	lower := strings.ToLower(key)
	// ut-docs#6606: provider references (exact names, so "reference" and
	// "key" stay readable).
	if lower == "ref" || lower == "transaction_ref" {
		return true
	}
	for _, marker := range [...]string{"b64", "token", "secret", "password", "passwd", "api_key", "apikey", "auth_value", "private_key"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// looksLikeSealedValue reports whether v is a JSON string carrying the
// ADR-0082 sealed-value prefix — ciphertext that must never reach a log
// line either (it is opaque, but logging it invites copy/paste of
// ciphertext into bug reports, and its presence in a plugin's answer is
// itself a bug worth NOT normalising).
func looksLikeSealedValue(v json.RawMessage) bool {
	return len(v) > 1 && v[0] == '"' && strings.HasPrefix(string(v[1:]), secrets.Prefix)
}

// maxAskNestingDepth caps how many levels deep redactField recurses into a
// field's own nested objects/arrays before it stops descending and falls
// back to judging the field only by its own size/name. Payment-gateway SDKs
// nest a couple of levels (e.g. answer.provider.auth_token); this is
// generous headroom for that while still bounding recursion against a
// pathological or malformed plugin response.
const maxAskNestingDepth = 8

// safeAskResultForLog returns out unchanged when it's already small and
// every field is safe to log as-is; otherwise any field whose raw JSON
// value exceeds maxAskFieldBytes, or whose name looks sensitive (a base64
// blob or a token/secret — looksLikeSensitiveFieldName), is replaced with
// an "<omitted: N bytes>" placeholder — the event's shape and small fields
// (ok/error/message) stay visible without ever logging the risky value
// itself. This check applies recursively (ut-docs#384): a nested object or
// array-of-objects is walked the same way, so a credential the top level
// doesn't name directly — e.g. a payment-gateway response shaped like
// {"approved":true,"provider":{"auth_token":"…"}} — is still caught, not
// just a top-level field. Non-object output, or an object that's still too
// large after redaction, falls back to hard (rune-safe) truncation. Despite
// the name, this is also wasmResultLogLine's redaction path for
// ".authorize" responses (ut-docs#245) — kept as one shared function rather
// than a second near-duplicate, since both are the same "blocking, value-
// returning hook" shape.
func safeAskResultForLog(out string) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &fields); err != nil {
		return truncateForLog(out)
	}

	redacted := false
	for k, v := range fields {
		if red, changed := redactField(k, v, 0); changed {
			fields[k] = red
			redacted = true
		}
	}
	if !redacted && len(out) <= maxAskLogBytes {
		return out
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return fmt.Sprintf("(redaction failed, %d bytes)", len(out))
	}
	return truncateForLog(string(b))
}

// redactField judges a single field the same way safeAskResultForLog's
// original top-level loop did — oversized or sensitively-named by key — and
// additionally recurses into a nested JSON object or array-of-objects
// (up to maxAskNestingDepth) so a credential doesn't have to sit at the top
// level to be caught. key is "" for an array element, which
// looksLikeSensitiveFieldName never matches — array elements are still
// covered by the size check and by recursing into their own fields.
// Returns the (possibly unchanged) value and whether anything was redacted.
func redactField(key string, v json.RawMessage, depth int) (json.RawMessage, bool) {
	if len(v) > maxAskFieldBytes || looksLikeSensitiveFieldName(key) || looksLikeSealedValue(v) {
		placeholder, _ := json.Marshal(fmt.Sprintf("<omitted: %d bytes>", len(v)))
		return placeholder, true
	}
	if depth >= maxAskNestingDepth {
		// Fail closed, not open: a value still shaped like an object/array
		// this deep can't be inspected further, so redact it wholesale by
		// size rather than let it through un-redacted just because
		// recursion stopped looking. A scalar this deep (already proven
		// safe by the size/name check above) is left alone.
		if len(v) > 0 && (v[0] == '{' || v[0] == '[') {
			placeholder, _ := json.Marshal(fmt.Sprintf("<omitted: %d bytes>", len(v)))
			return placeholder, true
		}
		return v, false
	}

	var obj map[string]json.RawMessage
	if json.Unmarshal(v, &obj) == nil && obj != nil {
		changed := false
		for k, nested := range obj {
			if red, didChange := redactField(k, nested, depth+1); didChange {
				obj[k] = red
				changed = true
			}
		}
		if !changed {
			return v, false
		}
		if b, err := json.Marshal(obj); err == nil {
			return b, true
		}
		return v, false
	}

	var arr []json.RawMessage
	if json.Unmarshal(v, &arr) == nil && arr != nil {
		changed := false
		for i, elem := range arr {
			if red, didChange := redactField("", elem, depth+1); didChange {
				arr[i] = red
				changed = true
			}
		}
		if !changed {
			return v, false
		}
		if b, err := json.Marshal(arr); err == nil {
			return b, true
		}
		return v, false
	}

	// v isn't an object or array -- check whether it's a JSON *string* whose
	// own content is itself JSON, one encoding layer removed from the
	// object/array case above. Some payment/gateway SDKs proxy a raw
	// upstream response by stashing it as an embedded JSON string (e.g.
	// {"provider":"{\"auth_token\":\"…\"}"}) rather than a nested object,
	// and json.Unmarshal(v, &obj) fails for that shape (a string isn't a
	// map), so without this branch the recursion above never triggers and
	// the embedded credential reaches the log verbatim (ut-docs#393, one
	// encoding removed from ut-docs#384's nested-object fix).
	//
	// Deliberately recurse unconditionally here rather than pre-checking
	// the decoded shape (object/array vs. scalar) before descending:
	// review of an earlier draft found that gating on shape stops after
	// exactly one unwrap, so a credential wrapped in TWO layers of
	// JSON-string encoding (a string containing a string containing an
	// object -- plausible if a payload passes through more than one layer
	// of proxying/serialization) still leaked, well within maxAskFieldBytes
	// at every layer. Recursing unconditionally lets each layer's own
	// object/array/string/scalar branch decide what to do with its own
	// content, cascading through however many layers actually exist; a
	// scalar payload (a JSON string containing just "42" or "\"x\"") still
	// self-terminates as a no-op two calls deeper, at negligible extra
	// cost given the 200-byte field cap this only ever runs under.
	// maxAskNestingDepth bounds the whole chain against a pathological or
	// malformed plugin response, same as it already bounds object/array
	// recursion.
	var strVal string
	if json.Unmarshal(v, &strVal) == nil {
		inner := json.RawMessage(strVal)
		if !json.Valid(inner) {
			return v, false
		}
		if red, didChange := redactField(key, inner, depth+1); didChange {
			// Re-encode the redacted content back into a JSON string so the
			// field's outer type (string) is preserved for the caller.
			if reencoded, err := json.Marshal(string(red)); err == nil {
				return reencoded, true
			}
		}
	}

	return v, false
}

// truncateForLog hard-caps s at maxAskLogBytes, cutting at a valid UTF-8
// rune boundary so a multi-byte character (e.g. an RTL export filename)
// never splits into invalid UTF-8 in the log.
func truncateForLog(s string) string {
	if len(s) <= maxAskLogBytes {
		return s
	}
	cut := maxAskLogBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return fmt.Sprintf("%s...(truncated, %d bytes total)", s[:cut], len(s))
}
