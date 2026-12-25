package pages

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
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
	urgentBlockerFn    = urgentBlocker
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

// newSwitchGate is the till's gate. A request that waited for a whole switch
// that was still running is refused with the cashier's message (review M2);
// the header lets the sale screen show it instead of a generic error.
func newSwitchGate() *switchgate.Gate {
	return &switchgate.Gate{Refuse: func(w http.ResponseWriter, r *http.Request) {
		logging.L().Warnf("urgent update: %s %s refused, the payment plugin switch was still running", r.Method, logging.MaskPath(r.URL.Path))
		w.Header().Set("X-UT-Payment-Switch", "1")
		w.Header().Set("Retry-After", "5")
		common.LocalizedError(w, r, http.StatusServiceUnavailable, "pos.error.plugin_updating")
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
		if err := plugins.UrgentMigrationsChanged(filepath.Join(paths.Plugins(), row.ID, row.Version), dir, m); err != nil {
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
		open = timedOpen(row.ID, reopen)
		// A manager's rollback is a request, so with the gate closed its note
		// is complete: read it again.
		if st, err := lockedUrgentState(ctx, d); err != nil {
			return err
		} else if p := st[row.ID]; p != nil && p.Held != "" && !plugins.VersionNewer(u.Version, p.Held) {
			return errUrgentBusy // the next tick says why it waits
		}
		sw.At = time.Now().UTC()
		return editUrgentPlugin(ctx, d, row.ID, func(p *urgentPlugin) { s := sw; p.Name, p.Switching = row.Name, &s })
	}
	_, err := cloudInstallPluginVersionWith(ctx, d, u.ListingID, u.Version, pre, false, nil, true)
	if err != nil {
		return urgentInstallFailed(ctx, d, row, sw, err, restoreRecord)
	}
	if code := settleUrgentSwitch(ctx, d, row.ID, sw, sw.At); code != "" {
		if code != urgentWaitFailed {
			urgentRetryAt.Store(row.ID, time.Now().Add(urgentBusyRetry))
		}
		return code
	}
	urgentRetryAt.Delete(row.ID)
	return ""
}

// timedOpen wraps the gate's open so that the time it was closed is logged
// (review M2: measured on every switch).
func timedOpen(pluginID string, reopen func()) func() {
	closed := time.Now()
	var once sync.Once
	return func() {
		once.Do(func() {
			reopen()
			logging.L().Infof("urgent update of %s: the till waited %d ms for the switch", pluginID, time.Since(closed).Milliseconds())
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
func urgentInstallFailed(ctx context.Context, d *common.Deps, row data.ManagedPluginRow, sw urgentSwitch, err error, restoreRecord func()) string {
	restoreRecord()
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
	case errors.Is(err, errUrgentBusy):
		code, retry = urgentWaitSale, urgentBusyRetry
	case errors.Is(err, errUrgentBroken):
		code = urgentWaitFailed
	}
	if refused != "" {
		code = refused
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
// it, or goes back to the old one. Called with the gate closed. closedAt is
// when the gate closed (zero: a switch finished at start, no budget). It
// returns "" when the new version is kept, urgentWaitFailed when the new
// version does not load (never tried again), and urgentWaitNetwork when the
// switch was given up for another reason and is tried again later (review L3, M2).
func settleUrgentSwitch(ctx context.Context, d *common.Deps, pluginID string, sw urgentSwitch, closedAt time.Time) (waitCode string) {
	err := urgentHealthyFn(ctx, d, pluginID, sw)
	if !closedAt.IsZero() {
		sw.GateClosedMS = time.Since(closedAt).Milliseconds()
		if err == nil && time.Since(closedAt) > urgentSwitchBudget {
			err = fmt.Errorf("%w: %d ms, budget %s", errUrgentSlow, sw.GateClosedMS, urgentSwitchBudget)
		}
	}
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
	if !final {
		if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) {
			if p.Tries == nil {
				p.Tries = map[string]int{}
			}
			p.Tries[sw.To]++
			final = p.Tries[sw.To] >= urgentMaxTries
		}); e != nil {
			logging.L().Errorf("%v", e)
		}
	}
	logging.L().Errorf("urgent update: %s@%s is not kept, going back to %s: %v", pluginID, sw.To, sw.From, err)
	ctx = context.WithoutCancel(ctx) // a shutdown must not leave the shop without cards
	if final {
		// Failed first: if going back fails too, it is still never tried again.
		if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) { p.markFailed(sw.To) }); e != nil {
			logging.L().Errorf("%v", e)
		}
	}
	if e := goBackFromUrgent(ctx, d, pluginID, sw); e != nil {
		// Switching stays: the next start tries to go back again.
		logging.L().Errorf("urgent update: going back to %s@%s failed: %v", pluginID, sw.From, e)
		auditUrgent(ctx, d, "plugin_urgent_update_failed", pluginID, sw, errors.Join(err, e))
		return urgentWaitFailed
	}
	if e := editUrgentPlugin(ctx, d, pluginID, func(p *urgentPlugin) { p.Switching = nil }); e != nil {
		logging.L().Errorf("%v", e)
	}
	auditUrgent(ctx, d, "plugin_urgent_update_undone", pluginID, sw, err)
	if final {
		return urgentWaitFailed
	}
	return urgentWaitNetwork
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
	publishUrgentWaiting(st)
	finishUrgentSwitches(ctx, d, st)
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
		if settleUrgentSwitch(ctx, d, id, sw, time.Time{}) != "" {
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
	if sw.GateClosedMS > 0 {
		payload["gate_closed_ms"] = sw.GateClosedMS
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
// till decides only when. errUrgentBusy means "later", never a failure.
// Everything else follows as before.
func followUrgentInstall(ctx context.Context, d *common.Deps, listingID, version string, install func(plugins.PreInstallCheck) (string, error)) (string, error) {
	rec, ok, err := plugins.NewInstallStatusStore(d.Db).Get(ctx, listingID)
	if err != nil || !ok || rec.PluginID == "" || rec.CurrentVersion == version {
		return install(nil)
	}
	id := rec.PluginID
	installed, active, err := plugins.InstalledManifest(ctx, d.Db, id)
	if err != nil || !active || installed.CanonicalType != plugins.CanonicalTypePayment {
		return install(nil)
	}
	if urgentBlocker(ctx, d, id) != "" {
		return "", errUrgentBusy // before anything is downloaded
	}
	restoreRecord := keepInstallRecord(ctx, d, listingID)
	open := func() {}
	defer func() { open() }()
	var closedAt time.Time
	msg, err := install(func(ctx context.Context, m *plugins.Manifest, dir string) error {
		if err := precompileUrgent(ctx, d, m, dir); err != nil {
			return err
		}
		if err := keepOldVersion(d, id, installed.Version); err != nil {
			return err
		}
		reopen, err := closeForUrgentSwitch(ctx, d, id, urgentFollowWait)
		if err == nil {
			open, closedAt = timedOpen(id, reopen), time.Now()
		}
		return err
	})
	sw := urgentSwitch{From: installed.Version, To: version}
	if err == nil && !closedAt.IsZero() && time.Since(closedAt) > urgentSwitchBudget {
		// Too slow: the old version comes back and the set is not converged,
		// so the next sync tries again (review M2).
		sw.GateClosedMS = time.Since(closedAt).Milliseconds()
		slow := fmt.Errorf("%w: %d ms, budget %s", errUrgentSlow, sw.GateClosedMS, urgentSwitchBudget)
		if e := goBackFromUrgent(context.WithoutCancel(ctx), d, id, sw); e != nil {
			logging.L().Errorf("urgent update: going back to %s@%s failed: %v", id, sw.From, e)
			auditUrgent(ctx, d, "plugin_urgent_update_failed", id, sw, errors.Join(slow, e))
			return msg, errors.Join(slow, e)
		}
		auditUrgent(ctx, d, "plugin_urgent_update_undone", id, sw, slow)
		err = errUrgentBusy
	}
	if errors.Is(err, errUrgentBusy) {
		restoreRecord()
	}
	if err == nil {
		if feed := refreshUrgentFeed(ctx, d, urgentFeedFresh); plugins.IsUrgent(feed, id, version) {
			sw.Reason = urgentReason(feed, id, version)
			sw.GateClosedMS = time.Since(closedAt).Milliseconds()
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
