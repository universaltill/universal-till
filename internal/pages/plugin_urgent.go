package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/universaltill/universal-till/internal/httpx"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/switchgate"
)

// Urgent safety fixes for our own payment plugins install by themselves while
// the till is idle (ADR-0287). Every other plugin update waits for a manager.
//
// Order of one switch: download, verify and compile while the shop sells;
// then close the gate (no changing request inside, no call into the plugin,
// nothing open: urgentBlocker) as the last step before the installer replaces
// the files; check that the new version runs, or go back; open the gate.

// vars so a test can shorten them.
var (
	urgentStartDelay   = 45 * time.Second
	urgentTickEvery    = 10 * time.Second
	urgentFeedEvery    = 15 * time.Minute
	urgentFeedFresh    = time.Minute
	urgentIdleWait     = time.Minute // how long a prepared switch waits for an idle till
	urgentFollowWait   = 10 * time.Second
	urgentIdlePoll     = 500 * time.Millisecond
	urgentBusyRetry    = time.Minute
	urgentErrorRetry   = 15 * time.Minute
	urgentInstallLimit = 15 * time.Minute

	urgentHTTPClient = netaccess.NewClient(20 * time.Second)
	urgentHealthyFn  = urgentHealthy
	// urgentSwitchBudget is how long a switch may keep the gate closed. It is
	// below switchgate.MaxWait, so a request that waited for a switch that
	// was kept never sees a refusal; a slower switch is given up (review M2).
	urgentSwitchBudget = 15 * time.Second
	// urgentSwitchStepFn runs with the gate closed, as the last step before
	// the installer switches the files. Tests make the switch slow or fail
	// with it; in production it does nothing.
	urgentSwitchStepFn = func(context.Context) error { return nil }
	// urgentMigrationsCheckFn is plugins.UrgentMigrationsChanged; tests
	// check that the install calls it (review N07).
	urgentMigrationsCheckFn = plugins.UrgentMigrationsChanged
	// urgentRawCheckFn is plugins.UrgentRawManifestChanged (review T12).
	urgentRawCheckFn = plugins.UrgentRawManifestChanged
	// urgentStuckAfter: a switch whose gate is still closed this long after it
	// closed is stuck (a restore that hangs); see timedOpen.
	urgentStuckAfter = 30 * time.Second
	urgentBlockerFn  = urgentBlocker
)

var (
	errUrgentBusy   = errors.New("urgent update: the till is busy")
	errUrgentBroken = errors.New("urgent update: the new version cannot be loaded")
	// errUrgentSlow: the switch kept the gate closed longer than
	// urgentSwitchBudget; it is given up and tried again later (review M2).
	errUrgentSlow = errors.New("urgent update: the switch took too long")
)

// urgentFeed is the last list the marketplace gave this process.
var urgentFeed struct {
	mu      sync.Mutex
	list    []plugins.UrgentUpdate
	asked   time.Time
	fetched time.Time
}

// urgentSwitchStatus answers the sale screen whether a payment plugin switch
// runs (review R4). A changing request that has waited 2 seconds asks it and
// shows the cashier the sentence; the page markup does not change.
func urgentSwitchStatus(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"switching": false, "message": ""}
		if d.SwitchGate.Closed() {
			key := "pos.notice.plugin_updating"
			if urgentStuck.Load() {
				key = "pos.error.plugin_stuck"
			}
			out["switching"] = true
			out["message"] = httpx.T(httpx.ResolveLocale(w, r), key)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(out)
	}
}

// newSwitchGate is the till's gate. A request that waited for a whole switch
// that was still running is refused with the cashier's message (review M2);
// the header lets the sale screen show it instead of a generic error.
func newSwitchGate() *switchgate.Gate {
	return &switchgate.Gate{Refuse: func(w http.ResponseWriter, r *http.Request) {
		logging.L().Warnf("urgent update: %s %s refused, the payment plugin switch was still running", r.Method, logging.MaskPath(r.URL.Path))
		w.Header().Set("X-UT-Payment-Switch", "1")
		w.Header().Set("Retry-After", "5")
		key := "pos.error.plugin_updating"
		if urgentStuck.Load() {
			key = "pos.error.plugin_stuck"
		}
		common.LocalizedError(w, r, http.StatusServiceUnavailable, key)
	}}
}

// urgentFeedMaxAge: a list older than this is no list (review L2).
const urgentFeedMaxAge = 30 * time.Minute

// urgentMaxTries: a version whose switch is given up for another reason than
// a load failure (slow, a read error) is tried again at most this many times
// in all, so there is never an install loop (review L3).
const urgentMaxTries = 3

// refreshUrgentFeed asks again when the last question is older than maxAge.
// A failed question, or a list older than urgentFeedMaxAge, means "nothing is
// urgent": nothing installs by itself on what the marketplace said long ago
// (review L2). Offline tills sell on, they only wait for a manager.
func refreshUrgentFeed(ctx context.Context, d *common.Deps, maxAge time.Duration) []plugins.UrgentUpdate {
	urgentFeed.mu.Lock()
	defer urgentFeed.mu.Unlock()
	if d.Cfg == nil || d.Cfg.Marketplace.EndpointURL == "" {
		return nil
	}
	if urgentFeed.asked.IsZero() || time.Since(urgentFeed.asked) >= maxAge {
		urgentFeed.asked = time.Now()
		list, err := plugins.FetchUrgentUpdates(ctx, urgentHTTPClient, d.Cfg.Marketplace.EndpointURL)
		if err != nil {
			logging.L().Infof("%v (no urgent installs until the list is read again)", err)
			urgentFeed.list, urgentFeed.fetched = nil, time.Time{}
			return nil
		}
		urgentFeed.list, urgentFeed.fetched = list, time.Now()
	}
	if urgentFeed.fetched.IsZero() || time.Since(urgentFeed.fetched) > urgentFeedMaxAge {
		return nil
	}
	return urgentFeed.list
}

// urgentBlocker names why plugin id must not be switched now, "" = free.
func urgentBlocker(ctx context.Context, d *common.Deps, pluginID string) string {
	if tillRestarting() || tillRestartBlocker(d) != "" {
		return urgentWaitSale
	}
	open, err := data.NewPluginOpenPaymentRepo(d.Db).HasOpenPayment(ctx, pluginID, time.Now())
	if err != nil {
		logging.L().Warnf("urgent update: %v", err)
		return urgentWaitSale // unknown = not free, and tried again
	}
	if open {
		return urgentWaitPayment
	}
	return ""
}

// closeForUrgentSwitch closes the till's gate once nothing is open, waiting at
// most wait. The caller must call open when the switch is over.
func closeForUrgentSwitch(ctx context.Context, d *common.Deps, pluginID string, wait time.Duration) (open func(), err error) {
	deadline := time.Now().Add(wait)
	for {
		if urgentBlockerFn(ctx, d, pluginID) == "" {
			if reopen, ok := d.SwitchGate.TryClose(); ok {
				// Closed first, then checked again: what started before is
				// seen here, what starts now waits at the gate.
				if urgentBlockerFn(ctx, d, pluginID) == "" {
					var wasm *plugins.WasmRuntime
					if d.Pm != nil {
						wasm = d.Pm.Wasm
					}
					if release, ok := wasm.TryHoldPlugin(pluginID); ok {
						return func() { release(); reopen() }, nil
					}
				}
				reopen()
			}
		}
		if !time.Now().Before(deadline) {
			return nil, errUrgentBusy
		}
		select {
		case <-time.After(urgentIdlePoll):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// StartUrgentPluginUpdates runs the loop. It costs nothing while the
// marketplace lists nothing: one small request every 15 minutes.
func StartUrgentPluginUpdates(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.urgentPluginUpdates")
		defer wg.Done()
		safely := func(what string, fn func()) {
			defer func() {
				if r := recover(); r != nil {
					logging.L().Errorf("urgent plugin update: %s: recovered from panic (will retry): %v", what, r)
				}
			}()
			fn()
		}
		safely("finish", func() { finishUrgentSwitchesAtStart(ctx, d) })
		next := time.NewTimer(urgentStartDelay)
		defer next.Stop()
		for {
			select {
			case <-next.C:
				safely("tick", func() { urgentUpdateTick(ctx, d) })
				next.Reset(urgentTickEvery)
			case <-ctx.Done():
				return
			}
		}
	}()
}

// urgentRetryAt holds back the next attempt per plugin after a busy till or
// a failed download. In memory: a restart may try at once.
var urgentRetryAt sync.Map // plugin id -> time.Time

func urgentUpdateTick(ctx context.Context, d *common.Deps) {
	if d.Settings == nil || d.Db == nil || !buildinfo.CurrentChannel().CodePluginInstallAllowed() {
		return // the App Store build never installs code (ADR-0194)
	}
	feed := refreshUrgentFeed(ctx, d, urgentFeedEvery)
	st, err := lockedUrgentState(ctx, d)
	if err != nil {
		logging.L().Errorf("%v; nothing installs by itself", err)
		return
	}
	publishUrgentWaiting(st)
	if len(feed) == 0 && len(st) == 0 {
		return
	}
	finishUrgentSwitches(ctx, d, st)
	if d.SyncPrimaryURL(ctx) != "" {
		// An additional till follows its main till (followUrgentInstall);
		// what waited while it was on its own is no longer its business.
		clearUrgentWaiting(ctx, d, st, nil)
		return
	}
	rows, err := data.NewPluginRepo(d.Db).ListManagedPlugins(ctx)
	if err != nil {
		logging.L().Warnf("urgent plugin updates: %v", err)
		return
	}
	records, err := plugins.NewInstallStatusStore(d.Db).List(ctx)
	if err != nil {
		logging.L().Warnf("urgent plugin updates: %v", err)
		return
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		if !row.IsActive {
			continue
		}
		mine := st[row.ID]
		if mine == nil {
			mine = &urgentPlugin{}
		}
		if mine.Switching != nil {
			seen[row.ID] = true // not settled yet: nothing new on top
			continue
		}
		all := plugins.UrgentCandidates(feed, row.ID, row.Version, "")
		if len(all) == 0 {
			continue
		}
		seen[row.ID] = true
		considerUrgent(ctx, d, row, mine, all, records)
	}
	clearUrgentWaiting(ctx, d, st, seen)
}

// clearUrgentWaiting drops the note of every plugin with nothing urgent left:
// installed by hand, unmarked, switched off or removed.
func clearUrgentWaiting(ctx context.Context, d *common.Deps, st urgentState, still map[string]bool) {
	for id, p := range st {
		if p != nil && p.Waiting != nil && !still[id] {
			if err := editUrgentPlugin(ctx, d, id, func(p *urgentPlugin) { p.Waiting = nil }); err != nil {
				logging.L().Warnf("%v", err)
			}
		}
	}
}

// considerUrgent installs the highest urgent version that may install by
// itself, and records why a higher one waits. One attempt per call.
func considerUrgent(ctx context.Context, d *common.Deps, row data.ManagedPluginRow, mine *urgentPlugin, all []plugins.UrgentUpdate, records map[string]plugins.InstallStatusRecord) {
	wait := func(u plugins.UrgentUpdate, code string) {
		if err := editUrgentPlugin(ctx, d, row.ID, func(p *urgentPlugin) {
			p.Name = row.Name
			p.Waiting = &urgentWaiting{Version: u.Version, Reason: u.Reason, Code: code}
		}); err != nil {
			logging.L().Warnf("%v", err)
		}
	}
	shown := false // the highest version decides what the manager reads
	for _, u := range all {
		code := ""
		rec, fromStore := records[u.ListingID]
		refused, known := mine.Refused[u.Version]
		switch {
		case mine.Held != "" && !plugins.VersionNewer(u.Version, mine.Held):
			code = urgentWaitRolledBack
		case mine.Failed[u.Version]:
			code = urgentWaitFailed
		case !fromStore || (rec.PluginID != "" && rec.PluginID != row.ID):
			code = urgentWaitManager // imported from a file
		case !plugins.TillCanRun(u.MinPOSVersion):
			code = urgentWaitTillOld
		case known && refused.From == row.Version && refused.Till == buildinfo.Version:
			code = refused.Code
		}
		if code != "" {
			if !shown {
				wait(u, code)
				shown = true
			}
			continue
		}
		if err := plugins.CheckNotRevoked(ctx, data.NewPluginRepo(d.Db), nil, row.ID, u.Version); err != nil {
			continue // withdrawn: not offered, whatever a stale list says
		}
		if t, ok := urgentRetryAt.Load(row.ID); ok && time.Now().Before(t.(time.Time)) {
			return
		}
		if code := urgentBlocker(ctx, d, row.ID); code != "" {
			if !shown {
				wait(u, code)
			}
			return
		}
		if code := installUrgent(ctx, d, row, u); code != "" && !shown {
			wait(u, code)
		}
		return
	}
}

// installUrgent does one switch. It answers why the version still waits, ""
// when it is installed.
func installUrgent(ctx context.Context, d *common.Deps, row data.ManagedPluginRow, u plugins.UrgentUpdate) (waitCode string) {
	ctx, cancel := context.WithTimeout(ctx, urgentInstallLimit)
	defer cancel()
	restoreRecord := keepInstallRecord(ctx, d, u.ListingID)
	sw := urgentSwitch{From: row.Version, To: u.Version, Reason: u.Reason}

	// The installer runs on swCtx: the switch clock cancels it at the limit,
	// so a switch ends there instead of running on with the gate closed (R1).
	swCtx, endSwitch := context.WithCancel(ctx)
	defer endSwitch()
	var clock *switchClock
	open := func() {}
	defer func() { open() }()
	pre := func(ctx context.Context, m *plugins.Manifest, dir string) error {
		installed, ok, err := plugins.InstalledManifest(ctx, d.Db, row.ID)
		if err != nil || !ok {
			return fmt.Errorf("urgent update: read the installed manifest: %w", errors.Join(err, errUrgentBusy))
		}
		if installed.Version != row.Version {
			return errUrgentBusy // a manager changed it meanwhile: look again
		}
		if err := plugins.VerifyUrgentRelease(installed, m, u); err != nil {
			return err
		}
		installedDir := filepath.Join(paths.Plugins(), row.ID, row.Version)
		if err := urgentMigrationsCheckFn(installedDir, dir, m); err != nil {
			return err
		}
		if err := urgentRawCheckFn(installedDir, dir); err != nil {
			return err
		}
		if err := precompileUrgent(ctx, d, m, dir); err != nil {
			return err
		}
		if err := keepOldVersion(d, row.ID, row.Version); err != nil {
			return err
		}
		if sw.Tenders, err = data.NewPluginOpenPaymentRepo(d.Db).ActiveTenders(ctx, row.ID); err != nil {
			return err
		}
		reopen, err := closeForUrgentSwitch(ctx, d, row.ID, urgentIdleWait)
		if err != nil {
			return err
		}
		open, clock = timedOpen(d, row.ID, sw, reopen), startSwitchClock(endSwitch)
		// A manager's rollback is a request, so with the gate closed its note
		// is complete: read it again.
		if st, err := lockedUrgentState(ctx, d); err != nil {
			return err
		} else if p := st[row.ID]; p != nil && p.Held != "" && !plugins.VersionNewer(u.Version, p.Held) {
			return errUrgentBusy // the next tick says why it waits
		}
		sw.At = time.Now().UTC()
		if err := editUrgentPlugin(ctx, d, row.ID, func(p *urgentPlugin) { s := sw; p.Name, p.Switching = row.Name, &s }); err != nil {
			return err
		}
		return urgentSwitchStepFn(ctx)
	}
	_, err := cloudInstallPluginVersionWith(swCtx, d, u.ListingID, u.Version, pre, false, nil, true)
	if clock.Fired() {
		return giveUpUrgentSwitch(ctx, d, row.ID, sw, clock, errors.Join(errUrgentSlow, err), restoreRecord)
	}
	if err != nil {
		clock.Stop()
		return urgentInstallFailed(ctx, d, row, sw, err, restoreRecord, clock != nil)
	}
	code := settleUrgentSwitch(swCtx, d, row.ID, sw, clock)
	clock.Stop()
	if code != "" {
		if code == urgentWaitNetwork {
			urgentRetryAt.Store(row.ID, time.Now().Add(urgentBusyRetry))
		}
		return code
	}
	urgentRetryAt.Delete(row.ID)
	return ""
}

// urgentStuck is true while a switch is stuck (review round 3).
var urgentStuck atomic.Bool

// switchClock ends a switch at urgentSwitchBudget (review R1): when the
// budget is over it cancels the switch's context, so the installer stops at
// its next step and the old version is put back. The gate is then closed for
// the budget plus the restore, both measured.
type switchClock struct {
	closedAt time.Time
	timer    *time.Timer
	fired    atomic.Bool
}

func startSwitchClock(end context.CancelFunc) *switchClock {
	c := &switchClock{closedAt: time.Now()}
	c.timer = time.AfterFunc(urgentSwitchBudget, func() { c.fired.Store(true); end() })
	return c
}

// Fired: the budget ran out. A nil clock (the gate never closed) never fires.
func (c *switchClock) Fired() bool { return c != nil && c.fired.Load() }

func (c *switchClock) Stop() {
	if c != nil {
		c.timer.Stop()
	}
}

// ClosedMS is how long the gate has been closed so far.
func (c *switchClock) ClosedMS() int64 {
	if c == nil {
		return 0
	}
	return time.Since(c.closedAt).Milliseconds()
}

// giveUpUrgentSwitch ends a switch that ran out of its budget: the old version
// is put back if the new one got in, the version is left to a manager
// ("install it when the till is quiet"), never failed for good (review R1, R3).
func giveUpUrgentSwitch(ctx context.Context, d *common.Deps, pluginID string, sw urgentSwitch, clock *switchClock, cause error, restoreRecord func()) string {
	clock.Stop()
	ctx = context.WithoutCancel(ctx) // a shutdown must not leave the shop without cards
	limitMS := clock.ClosedMS()
	start := time.Now()
	if version, _, _, err := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(ctx, pluginID); err != nil || version == sw.To {
		if e := goBackFromUrgent(ctx, d, pluginID, sw); e != nil {
			// Switching stays: the next start tries to go back again.
			logging.L().Errorf("urgent update: going back to %s@%s after a slow switch failed: %v", pluginID, sw.From, e)
			sw.GateClosedMS, sw.RestoreMS = clock.ClosedMS(), time.Since(start).Milliseconds()
			auditUrgent(ctx, d, "plugin_urgent_update_failed", pluginID, sw, errors.Join(cause, e))
			return urgentWaitFailed
		}
	}
	sw.GateClosedMS, sw.RestoreMS = clock.ClosedMS(), time.Since(start).Milliseconds()
	if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) {
		p.Switching = nil
		p.refuse(sw, urgentWaitQuiet)
	}); e != nil {
		logging.L().Errorf("%v", e)
	}
	if restoreRecord != nil {
		restoreRecord()
	}
	logging.L().Warnf("urgent update of %s %s -> %s given up at its limit: gate closed %d ms (limit reached after %d ms), restore %d ms",
		pluginID, sw.From, sw.To, sw.GateClosedMS, limitMS, sw.RestoreMS)
	auditUrgent(ctx, d, "plugin_urgent_update_undone", pluginID, sw, cause)
	return urgentWaitQuiet
}

// refuse leaves version sw.To to a manager for this installed version and build.
func (p *urgentPlugin) refuse(sw urgentSwitch, code string) {
	if p.Refused == nil {
		p.Refused = map[string]urgentRefused{}
	}
	p.Refused[sw.To] = urgentRefused{Code: code, From: sw.From, Till: buildinfo.Version}
}

// countUrgentTry counts a switch given up for another reason than a load
// failure or a slow switch. At urgentMaxTries the version is left to a
// manager; it is never failed for good (review L3, R2, R3).
func countUrgentTry(ctx context.Context, d *common.Deps, pluginID string, sw urgentSwitch) string {
	code := urgentWaitNetwork
	if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) {
		if p.Tries == nil {
			p.Tries = map[string]int{}
		}
		p.Tries[sw.To]++
		if p.Tries[sw.To] >= urgentMaxTries {
			p.refuse(sw, urgentWaitQuiet)
			code = urgentWaitQuiet
		}
	}); e != nil {
		logging.L().Errorf("%v", e)
	}
	return code
}

// timedOpen wraps the gate's open: the time it was closed is logged on every
// switch (review M2), and a watchdog reports a switch that is stuck (review
// round 3): urgentStuckAfter after the gate closed, with the gate still
// closed (a restore that waits on a lock held elsewhere), it writes an error
// log and an audit row, puts up the manager notice and makes the refusal say
// "The payment plugin update is stuck. Restart the till." The gate itself
// stays closed: see ADR-0287 section 4 for why a cash sale is not let through.
func timedOpen(d *common.Deps, pluginID string, sw urgentSwitch, reopen func()) func() {
	closed := time.Now()
	stuck := time.AfterFunc(urgentStuckAfter, func() {
		urgentStuck.Store(true)
		ctx := context.Background()
		sw.GateClosedMS = time.Since(closed).Milliseconds()
		logging.L().Errorf("urgent update of %s %s -> %s is stuck: the gate has been closed %d ms; restart the till", pluginID, sw.From, sw.To, sw.GateClosedMS)
		auditUrgent(ctx, d, "plugin_urgent_update_stuck", pluginID, sw, errors.New("the switch did not end"))
		// Saved at once, like quiet: after a restart the till does not try
		// this version again by itself (stuck, restart, stuck), and the try
		// counts (review round 4).
		if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) {
			p.Waiting = &urgentWaiting{Version: sw.To, Reason: sw.Reason, Code: urgentWaitStuck}
			p.refuse(sw, urgentWaitQuiet)
			if p.Tries == nil {
				p.Tries = map[string]int{}
			}
			p.Tries[sw.To]++
		}); e != nil {
			logging.L().Errorf("%v", e)
		}
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			wasStuck := !stuck.Stop()
			reopen()
			if wasStuck {
				urgentStuck.Store(false)
				logging.L().Warnf("urgent update of %s: the stuck switch ended after %d ms", pluginID, time.Since(closed).Milliseconds())
			} else {
				logging.L().Infof("urgent update of %s: the till waited %d ms for the switch", pluginID, time.Since(closed).Milliseconds())
			}
		})
	}
}

// keepOldVersion makes sure there is a copy to go back to; without one there
// is no switch.
func keepOldVersion(d *common.Deps, pluginID, version string) error {
	rm := plugins.NewRollbackManager(d.Db, paths.Plugins())
	if err := rm.StoreVersion(pluginID, version, filepath.Join(paths.Plugins(), pluginID, version)); err != nil && !rm.HasVersion(pluginID, version) {
		return fmt.Errorf("urgent update: keep a copy of %s@%s: %w", pluginID, version, err)
	}
	return nil
}

// urgentInstallFailed: the installer refused or stopped, so the old version
// is still the installed one.
//
// gateClosed: the failure came after the gate closed. If the new version got
// in anyway it is taken out again, and the try counts (review R2).
func urgentInstallFailed(ctx context.Context, d *common.Deps, row data.ManagedPluginRow, sw urgentSwitch, err error, restoreRecord func(), gateClosed bool) string {
	restoreRecord()
	counts := false
	code, retry := urgentWaitNetwork, urgentErrorRetry
	var refusal *plugins.UrgentRefusal
	var consent *plugins.PermissionConsentError
	refused := ""
	switch {
	case errors.As(err, &refusal):
		refused = map[string]string{"permissions": urgentWaitPermission, "till_too_old": urgentWaitTillOld}[refusal.Code]
		if refused == "" {
			refused = urgentWaitManager
		}
	case errors.As(err, &consent):
		refused = urgentWaitPermission
	case errors.Is(err, plugins.ErrTillTooOld):
		// Also a till function that is missing here (ut-docs#8952).
		refused = urgentWaitTillOld
	case errors.Is(err, errUrgentBusy):
		code, retry = urgentWaitSale, urgentBusyRetry
	case errors.Is(err, errUrgentBroken):
		code = urgentWaitFailed
	default:
		counts = gateClosed
	}
	if refused != "" {
		code = refused
	}
	if counts {
		wctx := context.WithoutCancel(ctx)
		if version, _, _, e := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(wctx, row.ID); e == nil && version == sw.To {
			if e := goBackFromUrgent(wctx, d, row.ID, sw); e != nil {
				logging.L().Errorf("urgent update: going back to %s@%s failed: %v", row.ID, sw.From, e)
			}
		}
		code = countUrgentTry(wctx, d, row.ID, sw)
	}
	if e := editUrgentPlugin(ctx, d, row.ID, func(p *urgentPlugin) {
		p.Switching = nil
		if refused != "" {
			if p.Refused == nil {
				p.Refused = map[string]urgentRefused{}
			}
			p.Refused[sw.To] = urgentRefused{Code: refused, From: sw.From, Till: buildinfo.Version}
		}
		if code == urgentWaitFailed {
			p.markFailed(sw.To)
		}
	}); e != nil {
		logging.L().Errorf("%v", e)
	}
	if code == urgentWaitFailed {
		auditUrgent(ctx, d, "plugin_urgent_update_failed", row.ID, sw, err)
	}
	urgentRetryAt.Store(row.ID, time.Now().Add(retry))
	if errors.Is(err, errUrgentBusy) {
		logging.L().Infof("urgent update of %s to %s waits: the till is in use", row.ID, sw.To)
	} else {
		logging.L().Warnf("urgent update of %s %s -> %s did not install (%s): %v", row.ID, sw.From, sw.To, code, err)
	}
	return code
}

func (p *urgentPlugin) markFailed(version string) {
	if p.Failed == nil {
		p.Failed = map[string]bool{}
	}
	p.Failed[version] = true
}

// settleUrgentSwitch checks the version that was just switched in and keeps
// it, or goes back to the old one. Called with the gate closed. clock is the
// switch's clock (nil: a switch finished at start, no budget). It returns ""
// when the new version is kept, urgentWaitFailed when the new version does not
// load (never tried again), urgentWaitQuiet when the switch ran out of time or
// failed urgentMaxTries times (a manager decides), and urgentWaitNetwork when
// it is tried again later (review L3, R1, R3).
func settleUrgentSwitch(ctx context.Context, d *common.Deps, pluginID string, sw urgentSwitch, clock *switchClock) (waitCode string) {
	err := urgentHealthyFn(ctx, d, pluginID, sw)
	if clock.Fired() {
		return giveUpUrgentSwitch(ctx, d, pluginID, sw, clock, errors.Join(errUrgentSlow, err), nil)
	}
	sw.GateClosedMS = clock.ClosedMS()
	sw.gateTimeUnknown = clock == nil
	if err == nil {
		if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) {
			s := sw
			p.Switching, p.Waiting, p.Last = nil, nil, &s
		}); e != nil {
			logging.L().Errorf("%v", e)
		}
		auditUrgent(ctx, d, "plugin_urgent_update_applied", pluginID, sw, nil)
		logging.L().Infof("urgent update installed: %s %s -> %s (%s)", pluginID, sw.From, sw.To, sw.Reason)
		return ""
	}
	final := errors.Is(err, errUrgentBroken)
	logging.L().Errorf("urgent update: %s@%s is not kept, going back to %s: %v", pluginID, sw.To, sw.From, err)
	ctx = context.WithoutCancel(ctx) // a shutdown must not leave the shop without cards
	if final {
		// Failed first: if going back fails too, it is still never tried again.
		if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) { p.markFailed(sw.To) }); e != nil {
			logging.L().Errorf("%v", e)
		}
	}
	start := time.Now()
	if e := goBackFromUrgent(ctx, d, pluginID, sw); e != nil {
		// Switching stays: the next start tries to go back again.
		logging.L().Errorf("urgent update: going back to %s@%s failed: %v", pluginID, sw.From, e)
		auditUrgent(ctx, d, "plugin_urgent_update_failed", pluginID, sw, errors.Join(err, e))
		return urgentWaitFailed
	}
	sw.RestoreMS = time.Since(start).Milliseconds()
	if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) { p.Switching = nil }); e != nil {
		logging.L().Errorf("%v", e)
	}
	auditUrgent(ctx, d, "plugin_urgent_update_undone", pluginID, sw, err)
	if final {
		return urgentWaitFailed
	}
	return countUrgentTry(ctx, d, pluginID, sw)
}

func goBackFromUrgent(ctx context.Context, d *common.Deps, pluginID string, sw urgentSwitch) error {
	if err := plugins.NewRollbackManager(d.Db, paths.Plugins()).RollbackDiscardingCurrent(ctx, pluginID, sw.From, "system"); err != nil {
		return err
	}
	store := plugins.NewInstallStatusStore(d.Db)
	if records, err := store.List(ctx); err == nil {
		for _, rec := range records {
			if rec.PluginID == pluginID && rec.CurrentVersion == sw.To {
				rec.CurrentVersion = sw.From
				_ = store.Save(ctx, rec)
			}
		}
	}
	if err := d.ReloadPlugins(ctx); err != nil {
		logging.L().Warnf("urgent update: reload after going back: %v", err)
	}
	if err := plugins.RemoveVersionDir(paths.Plugins(), pluginID, sw.To); err != nil {
		logging.L().Warnf("urgent update: remove %s@%s: %v", pluginID, sw.To, err)
	}
	return nil
}

// urgentHealthy: the new version is the installed one, its module is loaded,
// and the shop did not lose its card tender.
func urgentHealthy(ctx context.Context, d *common.Deps, pluginID string, sw urgentSwitch) error {
	version, state, installed, err := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(ctx, pluginID)
	switch {
	case err != nil:
		return err
	case !installed || version != sw.To:
		return fmt.Errorf("%w: installed version is %q", errUrgentBroken, version)
	case state == data.PluginStateBroken:
		return fmt.Errorf("%w: the plugin is marked broken", errUrgentBroken)
	}
	m, ok, err := plugins.InstalledManifest(ctx, d.Db, pluginID)
	if err != nil {
		return err // a read error, not the new version's fault
	}
	if !ok {
		return fmt.Errorf("%w: the plugin is not active", errUrgentBroken)
	}
	if m.Runtime == "wasm" && d.Pm != nil && d.Pm.Wasm != nil && !d.Pm.Wasm.Loaded(pluginID, sw.To) {
		return fmt.Errorf("%w: the module is not loaded", errUrgentBroken)
	}
	n, err := data.NewPluginOpenPaymentRepo(d.Db).ActiveTenders(ctx, pluginID)
	if err != nil {
		return err
	}
	if sw.Tenders > 0 && n == 0 {
		return fmt.Errorf("%w: the plugin no longer offers a tender", errUrgentBroken)
	}
	return nil
}

// precompileUrgent loads the new module once while the shop still sells: a
// module that cannot be compiled never reaches the switch, and the switch
// itself then finds it in the compile cache.
func precompileUrgent(ctx context.Context, d *common.Deps, m *plugins.Manifest, dir string) error {
	if m.Runtime != "wasm" || d.Pm == nil || d.Pm.Wasm == nil {
		return nil
	}
	exe := m.Executable
	if exe == "" {
		exe = strings.TrimPrefix(m.Entrypoint, "./")
	}
	if _, err := d.Pm.Wasm.Precompile(ctx, m.ID, m.Version, filepath.Join(dir, exe)); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			return fmt.Errorf("urgent update: read the module: %w", err) // the disk, not the module (review L3)
		}
		return fmt.Errorf("%w: %w", errUrgentBroken, err)
	}
	return nil
}

// finishUrgentSwitchesAtStart checks a switch that a power cut or restart cut
// off at once, not after the start delay: the shop may want to take a card.
func finishUrgentSwitchesAtStart(ctx context.Context, d *common.Deps) {
	if d.Settings == nil || d.Db == nil {
		return
	}
	st, err := lockedUrgentState(ctx, d)
	if err != nil {
		logging.L().Errorf("%v", err)
		return
	}
	clearStuckNotices(ctx, d, st)
	publishUrgentWaiting(st)
	finishUrgentSwitches(ctx, d, st)
	if st, err = lockedUrgentState(ctx, d); err == nil {
		publishUrgentWaiting(st)
	}
}

// clearStuckNotices: "restart the till" is done once the till starts again
// (review round 4). The notice becomes the quiet one when the version still
// waits for a manager on the installed version, and goes away otherwise
// (the start-up check kept the new version, or the plugin changed).
func clearStuckNotices(ctx context.Context, d *common.Deps, st urgentState) {
	for id, p := range st {
		if p == nil || p.Waiting == nil || p.Waiting.Code != urgentWaitStuck {
			continue
		}
		installed, _, _, err := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(ctx, id)
		if err != nil {
			logging.L().Errorf("urgent update: %v", err)
			continue
		}
		if e := editUrgentPlugin(ctx, d, id, func(p *urgentPlugin) {
			if p.Waiting == nil || p.Waiting.Code != urgentWaitStuck {
				return
			}
			if r, ok := p.Refused[p.Waiting.Version]; ok && r.From == installed && plugins.VersionNewer(p.Waiting.Version, installed) {
				p.Waiting.Code = urgentWaitQuiet
			} else {
				p.Waiting = nil
			}
		}); e != nil {
			logging.L().Errorf("%v", e)
		}
	}
}

// finishUrgentSwitches settles every switch that is still marked as running.
// The loop calls it again until none is left.
func finishUrgentSwitches(ctx context.Context, d *common.Deps, st urgentState) {
	for id, p := range st {
		if p == nil || p.Switching == nil {
			continue
		}
		if t, ok := urgentRetryAt.Load(id); ok && time.Now().Before(t.(time.Time)) {
			continue
		}
		sw := *p.Switching
		version, _, _, err := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(ctx, id)
		if err != nil {
			logging.L().Errorf("urgent update: %v", err)
			continue
		}
		if version != sw.To { // the switch never happened, or was undone
			_ = editUrgentPlugin(ctx, d, id, func(p *urgentPlugin) { p.Switching = nil })
			continue
		}
		open := func() {}
		if urgentHealthyFn(ctx, d, id, sw) != nil { // going back needs an idle till
			if open, err = closeForUrgentSwitch(ctx, d, id, urgentFollowWait); err != nil {
				continue
			}
		}
		if settleUrgentSwitch(ctx, d, id, sw, nil) != "" {
			urgentRetryAt.Store(id, time.Now().Add(urgentErrorRetry))
		}
		open()
	}
}

// keepInstallRecord reads the listing's install record now and returns a
// function that puts it back: a switch that only waits is not a failed
// install the manager should read about.
func keepInstallRecord(ctx context.Context, d *common.Deps, listingID string) func() {
	store := plugins.NewInstallStatusStore(d.Db)
	rec, ok, err := store.Get(ctx, listingID)
	if err != nil || !ok {
		return func() {}
	}
	return func() {
		if err := store.Save(context.WithoutCancel(ctx), rec); err != nil {
			logging.L().Warnf("urgent update: restore the install record of %s: %v", listingID, err)
		}
	}
}

func auditUrgent(ctx context.Context, d *common.Deps, action, pluginID string, sw urgentSwitch, cause error) {
	payload := map[string]any{"from": sw.From, "to": sw.To, "reason": sw.Reason}
	// An undone row always says both times, 0 included: a give-up faster
	// than a millisecond rounds to 0 and is still a time (reviewer, 3166).
	// Only a gate time nobody measured is left out.
	undone := action == "plugin_urgent_update_undone"
	if sw.GateClosedMS > 0 || (undone && !sw.gateTimeUnknown) {
		payload["gate_closed_ms"] = sw.GateClosedMS
	}
	if sw.RestoreMS > 0 || undone {
		payload["restore_ms"] = sw.RestoreMS
	}
	if cause != nil {
		payload["error"] = cause.Error()
	}
	if err := data.NewPluginRepo(d.Db).InsertAudit(context.WithoutCancel(ctx), nil, action, pluginID, payload, time.Now().UTC()); err != nil {
		logging.L().Errorf("urgent update: audit %s %s: %v", action, pluginID, err)
	}
}

// followUrgentInstall is the additional till's install of the version its
// main till runs (convergePluginSet). Every version change of an active
// payment plugin waits for an idle till, whether or not the version is on
// this till's urgent list (review M1): the main till decided the version, this
// till decides only when. The switch has the same limit, the same three tries
// and the same manager notice as on the main till (review R1, R2, R3).
// errUrgentBusy means "later", never a failure. Everything else follows as
// before.
func followUrgentInstall(ctx context.Context, d *common.Deps, listingID, version string, install func(context.Context, plugins.PreInstallCheck) (string, error)) (string, error) {
	rec, ok, err := plugins.NewInstallStatusStore(d.Db).Get(ctx, listingID)
	if err != nil || !ok || rec.PluginID == "" || rec.CurrentVersion == version {
		return install(ctx, nil)
	}
	id := rec.PluginID
	installed, active, err := plugins.InstalledManifest(ctx, d.Db, id)
	if err != nil || !active || installed.CanonicalType != plugins.CanonicalTypePayment {
		return install(ctx, nil)
	}
	sw := urgentSwitch{From: installed.Version, To: version}
	if st, err := readUrgentState(ctx, d); err == nil {
		if p := st[id]; p != nil {
			if r, known := p.Refused[version]; p.Failed[version] || (known && r.From == installed.Version && r.Till == buildinfo.Version) {
				return "", errUrgentBusy // a manager installs it; nothing is downloaded
			}
		}
	}
	if urgentBlocker(ctx, d, id) != "" {
		return "", errUrgentBusy // before anything is downloaded
	}
	restoreRecord := keepInstallRecord(ctx, d, listingID)
	swCtx, endSwitch := context.WithCancel(ctx)
	defer endSwitch()
	var clock *switchClock
	open := func() {}
	defer func() { open() }()
	msg, err := install(swCtx, func(ctx context.Context, m *plugins.Manifest, dir string) error {
		if err := precompileUrgent(ctx, d, m, dir); err != nil {
			return err
		}
		if err := keepOldVersion(d, id, installed.Version); err != nil {
			return err
		}
		reopen, err := closeForUrgentSwitch(ctx, d, id, urgentFollowWait)
		if err != nil {
			return err
		}
		open, clock = timedOpen(d, id, urgentSwitch{From: installed.Version, To: version}, reopen), startSwitchClock(endSwitch)
		return urgentSwitchStepFn(ctx)
	})
	feed := refreshUrgentFeed(ctx, d, urgentFeedFresh)
	sw.Reason = urgentReason(feed, id, version)
	waitFor := func(code string) {
		if code == urgentWaitQuiet || code == urgentWaitFailed {
			if e := editUrgentPlugin(context.WithoutCancel(ctx), d, id, func(p *urgentPlugin) {
				p.Waiting = &urgentWaiting{Version: version, Reason: sw.Reason, Code: code}
			}); e != nil {
				logging.L().Errorf("%v", e)
			}
		}
	}
	switch {
	case clock.Fired():
		waitFor(giveUpUrgentSwitch(ctx, d, id, sw, clock, errors.Join(errUrgentSlow, err), restoreRecord))
		return msg, errUrgentBusy
	case errors.Is(err, errUrgentBusy):
		clock.Stop()
		restoreRecord()
	case err != nil && clock != nil:
		// Failed after the gate closed: take the new version out if it got
		// in, and count the try (review R2).
		clock.Stop()
		wctx := context.WithoutCancel(ctx)
		if v, _, _, e := data.NewSyncPluginsRepo(d.Db).InstalledPluginVersion(wctx, id); e == nil && v == version {
			if e := goBackFromUrgent(wctx, d, id, sw); e != nil {
				logging.L().Errorf("urgent update: going back to %s@%s failed: %v", id, sw.From, e)
			}
		}
		waitFor(countUrgentTry(wctx, d, id, sw))
	case err == nil:
		clock.Stop()
		if plugins.IsUrgent(feed, id, version) {
			sw.GateClosedMS = clock.ClosedMS()
			auditUrgent(ctx, d, "plugin_urgent_update_applied", id, sw, nil)
		}
	}
	return msg, err
}

func urgentReason(feed []plugins.UrgentUpdate, pluginID, version string) string {
	for _, u := range feed {
		if u.PluginID == pluginID && u.Version == version {
			return u.Reason
		}
	}
	return ""
}
