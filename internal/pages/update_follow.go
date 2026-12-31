package pages

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// Replica follows its main till's version (ut-docs#2738, ADR-0114 §5).
//
// #2726 left a replica's nightly update off: "latest" could run it ahead of
// a main till that can't update itself. Instead, a replica installs EXACTLY
// its main till's version, from GitHub (never from the main till), at the
// first 30 s scheduler tick with no open sale. The target is the version in
// the live link's hello, else the one GET /api/sync/ping last answered with
// (sync.main_version), so a polling replica follows too. The existing ticker
// gives "at start", "on a new hello/ping" and the periodic re-check for free.
// Main and standalone tills never get here: their nightly path is unchanged.
//
// Offline-first: this runs on the scheduler goroutine, never in a sale; a
// GitHub outage is just a failed attempt, tried again at the next start.

const (
	keyFollowAttempted = data.UpdateFollowAttemptedSettingsKey // per-till: the target last tried
	keyFollowError     = data.UpdateFollowErrorSettingsKey     // per-till: "", followApplying or "failed:<code>"
	keyMainVersion     = "sync.main_version"                   // per-till (sync.*): the version the main till's ping answered with
)

// followApplying marks an attempt in progress. A till that restarts with it
// still set was interrupted mid-download, so it tries again.
const followApplying = "applying"

// autoUpdateApplyVersion is a seam so tests never call the real
// selfupdate.ApplyVersion (which would re-exec the test binary).
var autoUpdateApplyVersion = selfupdate.ApplyVersionWhenIdle

// followRun is the target this process has already attempted: one attempt
// per target per run, so a failing release never loops. Kept in memory on
// purpose — a restart is the retry.
var followRun followAttempt

type followAttempt struct {
	mu     sync.Mutex
	target string
}

func (a *followAttempt) get() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.target
}

func (a *followAttempt) set(v string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.target = v
}

// update.fleet_follow (ADR-0114 §5, ut-docs#2739) is the shop-wide choice of
// WHEN an additional till installs its main till's version. It is set on the
// main till and replicates (the update. prefix is shop-wide). Unset means
// next_idle, the default, stored as "" like update.auto_enabled; "nightly"
// is the explicit choice; any other stored value reads as next_idle.
const (
	keyFleetFollow = "update.fleet_follow"

	followPolicyNextIdle = "next_idle"
	followPolicyNightly  = "nightly"
)

// followPolicyOf normalises a stored update.fleet_follow value.
func followPolicyOf(stored string) string {
	if strings.TrimSpace(stored) == followPolicyNightly {
		return followPolicyNightly
	}
	return followPolicyNextIdle
}

// followMaxJitter bounds the random wait before a next_idle till first acts
// on a new target, so a fleet that sees the same hello does not download
// from GitHub (and restart) in the same second.
const followMaxJitter = 120 * time.Second

// followJitterDelay is a seam so tests pin the random wait (0–120 s).
var followJitterDelay = func() time.Duration {
	return time.Duration(rand.IntN(int(followMaxJitter/time.Second)+1)) * time.Second
}

// followJitterWait is the armed wait for one target, in memory on purpose (a
// restart draws a new one). Only followTick arms it: followInputsOf runs on
// every Settings render and chip poll and must not start the clock.
var followJitterWait followWait

type followWait struct {
	mu        sync.Mutex
	target    string
	notBefore time.Time
}

// deadline is the armed notBefore for target, if one is armed.
func (w *followWait) deadline(target string) (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.target == "" || w.target != target {
		return time.Time{}, false
	}
	return w.notBefore, true
}

// armIfNone arms notBefore for target unless target already has a deadline
// (a later tick must not push an armed deadline out). A new target replaces
// the old one's.
func (w *followWait) armIfNone(target string, notBefore time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.target == target {
		return
	}
	w.target, w.notBefore = target, notBefore
}

// rearm sets a new wait for target, also over one that has passed.
func (w *followWait) rearm(target string, notBefore time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.target, w.notBefore = target, notBefore
}

// followFileRetry is the wait before a target whose release lacked this
// till's file is tried again.
const followFileRetry = time.Hour

// fileNotReady reports whether the last check found version without a file for
// this till's system, for now or for good (updates.Status, ut-docs#8981).
func fileNotReady(version string) bool {
	st := autoUpdateCurrent()
	return (st.NotReady || st.NoFile) && normVersion(st.Latest) == version
}

// shiftCloseInFlight counts CloseShift requests being handled right now
// (cash count, totals, the next float). An unattended restart in the middle
// would drop the close, so autoUpdateBusy reads it.
var shiftCloseInFlight atomic.Int32

// followForced is the target an operator's "Update now" asked for on the
// main till's Tills page (ut-docs#2945): a fleet frame naming the version
// the main till's own hello names. In memory on purpose — one attempt per
// press: followTick clears it when the attempt starts, and a restart
// forgets an unspent press.
var followForced followAttempt

// followKick asks the auto-update scheduler to run a tick now instead of at
// its next 30 s tick (capacity 1: presses coalesce). The scheduler is the
// only goroutine that ever applies an update, so a press can never start a
// second, concurrent install.
var followKick = make(chan struct{}, 1)

// onFleetUpdate takes a fleet frame from the main till (ADR-0114 §5). It is
// accepted only as "update now" to exactly the version the main till's
// hello names (mainVersion) — the frame cannot point this till at any
// other release (§7: frames can do little). Everything else the follow
// rule still decides: replica, newer release, UT_UPDATE_CHECK, an install
// that can replace itself, no open sale. Never blocks the link loop.
func onFleetUpdate(f fleetlink.FleetPayload, mainVersion string) {
	target := normVersion(f.Target)
	if !f.Now || !releaseVersion(target) || target != normVersion(mainVersion) {
		logging.L().Infof("auto-update: ignored an update request for %q (main till runs %q)", f.Target, mainVersion)
		return
	}
	followForced.set(target)
	logging.L().Infof("auto-update: the main till asked this till to update to v%s now", target)
	select {
	case followKick <- struct{}{}:
	default: // a kick is already pending
	}
}

// followInputs is everything the follow rule reads, gathered by
// followInputsOf so the rule itself stays pure and table-tested.
type followInputs struct {
	Replica          bool   // sync.primary_url is set
	This, Target     string // this build's version; the main till's
	AutoEnabled      string // update.auto_enabled as replicated from the main till
	ChecksOn         bool   // updates.Enabled(): UT_UPDATE_CHECK not switched off
	Supported        bool   // selfupdate.Supported()
	Busy             bool   // an open basket, kiosk basket or table session
	AttemptedThisRun string // followRun
	LastAttempted    string // keyFollowAttempted
	LastError        string // keyFollowError
	Forced           bool   // an "Update now" press names Target (followForced)
	Policy           string // update.fleet_follow, normalised: followPolicyNextIdle or followPolicyNightly
	InNightlySlot    bool   // now is in the main till's update.auto_time window plus THIS till's offset
	SlotDate         string // the autoUpdateSlot opening date while InNightlySlot, else ""
	LastNightlySlot  string // update.auto_last_attempt: the slot date last acted in
	JitterDue        bool   // the next_idle random wait for Target has been armed and has passed
}

// normVersion drops the optional leading v (updates.Newer compares bare
// dotted numbers, and would read "v1.4.0" as 0).
func normVersion(v string) string { return strings.TrimPrefix(strings.TrimSpace(v), "v") }

// followSettled reports whether the last run's attempt at target ended in a
// way that must not simply repeat: failed, or staged without the till ever
// arriving on target (a release whose binary doesn't report its tag would
// otherwise restart the till every 30 s).
func followSettled(in followInputs) (failed, noEffect bool) {
	if normVersion(in.LastAttempted) != normVersion(in.Target) {
		return false, false
	}
	return strings.HasPrefix(in.LastError, "failed:"), in.LastError == ""
}

// followDecision is the follow rule. It acts only when the main till runs a
// newer release than this one (never a downgrade, never past it), the shop
// hasn't switched updates off, this install can replace itself, no sale is
// open, and this target hasn't already been tried — once per run, and not
// again after an attempt that took effect without moving the version. Under
// the nightly policy the once-per-run guard is replaced by once per slot date
// (update.auto_last_attempt, written before the apply), so a failed target is
// retried at the next night's slot; a no-effect target is still never retried.
//
// An operator's "Update now" (Forced, ut-docs#2945) overrides only the
// shop's automatic-updates switch and the once-per-run / no-effect guards —
// a press is one more deliberate attempt. It never overrides a dev build,
// a downgrade, UT_UPDATE_CHECK, an install that can't replace itself, or
// an open sale.
//
// update.fleet_follow (ADR-0114 §5) decides when, once the checks above pass
// and before the busy check: "nightly" acts only inside the nightly slot
// (nightly_wait); the default "next_idle" acts after a random 0–120 s wait
// for a new target (jitter_wait), then at the first tick with no open sale.
// "Update now" skips both waits.
func followDecision(in followInputs) (act bool, why string) {
	switch {
	case !in.Replica:
		return false, "not_replica"
	case !releaseVersion(in.This) || !releaseVersion(in.Target):
		return false, "not_release" // a dev build never self-updates; an unknown target is no target
	case !updates.Newer(normVersion(in.Target), normVersion(in.This)):
		return false, "not_newer"
	case !in.ChecksOn, in.AutoEnabled == "false" && !in.Forced:
		return false, "off"
	case !in.Supported:
		return false, "unsupported"
	case !in.Forced && in.Policy != followPolicyNightly && normVersion(in.AttemptedThisRun) == normVersion(in.Target):
		return false, "attempted"
	}
	if _, noEffect := followSettled(in); noEffect && !in.Forced {
		return false, "no_effect"
	}
	if !in.Forced {
		if in.Policy == followPolicyNightly {
			if !in.InNightlySlot {
				return false, "nightly_wait"
			}
			// One automatic attempt per slot date, success or failure
			// (ut-docs#6552): a failed target is retried at the next
			// night's slot, never in a loop. A busy window is checked below
			// and does not spend the slot; only acting writes the date.
			if in.SlotDate != "" && in.SlotDate == in.LastNightlySlot {
				return false, "attempted"
			}
		} else if !in.JitterDue {
			return false, "jitter_wait"
		}
	}
	if in.Busy {
		return false, "busy"
	}
	if in.Forced {
		return true, "update_now"
	}
	return true, "follow"
}

// followBehind reports whether this till is a replica running an older
// release than its main till.
func followBehind(in followInputs) bool {
	return in.Replica && releaseVersion(in.This) && releaseVersion(in.Target) &&
		updates.Newer(normVersion(in.Target), normVersion(in.This))
}

// followReportState is the update_state this till reports to its main
// till (ADR-0114 §2's states only; the Tills page roster, ut-docs#2945):
// "downloading" while this run's attempt at the target is in progress,
// "waiting-safe-moment" while that attempt (or one that would start now)
// waits for an open sale to end, "failed:<code>" when the last attempt at
// it failed, and "failed:unsupported" when it is behind and can't replace
// itself (portable Windows zip, Android, unwritable install) — the roster
// reads that one as "needs the installer".
func followReportState(in followInputs) string {
	if !followBehind(in) {
		return "idle"
	}
	target := normVersion(in.Target)
	if normVersion(in.LastAttempted) == target {
		switch {
		case in.LastError == followApplying && normVersion(in.AttemptedThisRun) == target:
			// ApplyVersionWhenIdle downloads, then holds the restart until
			// no sale is open: with one open, say it is waiting.
			if in.Busy {
				return "waiting-safe-moment"
			}
			return "downloading"
		case strings.HasPrefix(in.LastError, "failed:"):
			return in.LastError
		}
	}
	if !in.Supported {
		return "failed:unsupported"
	}
	if _, why := followDecision(in); why == "busy" {
		return "waiting-safe-moment"
	}
	return "idle"
}

// followCanInstall is what the chip says about a newer target: true when
// this till will install it by itself (now, or once the sale is done),
// false when someone has to — Android/portable Windows zip/unwritable, switched off, or
// this target's attempt failed or didn't take.
func followCanInstall(in followInputs) bool {
	if !in.Supported || in.AutoEnabled == "false" || !in.ChecksOn {
		return false
	}
	failed, noEffect := followSettled(in)
	return !failed && !noEffect
}

// followLine is what Settings → Software update says on an additional
// till (ut-docs#2949, #4031, #4053): "follows" only when this till will
// install the main till's version by itself. Otherwise the reason, in
// followDecision's order: "main_off" (automatic updates off on the main
// till), "checks_off" (UT_UPDATE_CHECK switched off on this till),
// "manual" (behind, and this install can't replace itself) or "failed"
// (behind, and the last attempt at this target failed or didn't take), or
// "failed_nightly" (nightly policy, the last attempt failed and is retried
// by itself at the next nightly slot).
func followLine(in followInputs) string {
	switch {
	case in.AutoEnabled == "false":
		return "main_off"
	case !in.ChecksOn:
		return "checks_off"
	case !followBehind(in):
		return "follows"
	case !in.Supported:
		return "manual"
	}
	if failed, noEffect := followSettled(in); failed || noEffect {
		if failed && !noEffect && in.Policy == followPolicyNightly {
			return "failed_nightly" // retried by itself at the next nightly slot (ut-docs#6552)
		}
		return "failed"
	}
	return "follows"
}

// followTargetOf picks the target: the live link's hello version, else the
// last pinged one.
func followTargetOf(hasClient bool, st fleetlink.ClientStatus, stored string) string {
	if hasClient && st.Linked && strings.TrimSpace(st.MainVersion) != "" {
		return strings.TrimSpace(st.MainVersion)
	}
	return strings.TrimSpace(stored)
}

// followTarget is the main till's version as this till knows it now.
func followTarget(ctx context.Context, d *common.Deps) string {
	stored, _, _ := d.Settings.Get(ctx, keyMainVersion)
	var st fleetlink.ClientStatus
	if d.LinkClient != nil {
		st = d.LinkClient.Status()
	}
	return followTargetOf(d.LinkClient != nil, st, stored)
}

// autoUpdateBusy: an unattended restart would destroy an open basket. A
// payment in flight is covered by this: the basket keeps its lines until the
// tender completes. A shift close in flight (shiftCloseInFlight) counts too.
// Both
// engines (ut-docs#449) and table-QR sessions (ADR-0103, ut-docs#2261);
// d.KioskEngine is nil in some test harnesses, HasItems is nil-safe.
// HasItemsOrByHand(), not ItemCount() (ut-docs#3596): a resumed kiosk
// pay-at-counter order can be live with zero priced lines and only "add by
// hand" ones (ut-docs#3586) — its held_sales row is already gone, so an
// unattended restart that treats it as idle loses the order outright.
func autoUpdateBusy(d *common.Deps) bool {
	return shiftCloseInFlight.Load() > 0 ||
		d.Engine.HasItemsOrByHand() ||
		(d.KioskEngine != nil && d.KioskEngine.HasItemsOrByHand()) ||
		d.SelfOrderSessions.HasItems()
}

// autoUpdateIdle is the restart gate for every update: the release can take
// minutes to download, during trading hours on a replica, so the restart
// waits until nothing is open (ut-docs#2738 review). It is the rule a payment
// plugin switch uses (urgentBlocker and closeForUrgentSwitch, ADR-0287):
// tillRestartBlocker, and no request that changes something is running, which
// is how a refund shows (it has no basket). The gate is closed only for the
// question and opened again at once (ut-docs#8701).
func autoUpdateIdle(d *common.Deps) func() bool {
	return func() bool {
		if tillRestartBlocker(d) != "" {
			return false
		}
		if d.SwitchGate == nil { // some test harnesses
			return true
		}
		open, ok := d.SwitchGate.TryClose()
		if !ok {
			return false
		}
		defer open()
		return tillRestartBlocker(d) == ""
	}
}

// followInputsOf reads the inputs for this till now. It never changes the
// jitter state (the Settings page and the chip call it).
func followInputsOf(ctx context.Context, d *common.Deps) followInputs {
	return followInputsAt(ctx, d, time.Now())
}

// followInputsAt is followInputsOf for a given wall-clock time.
func followInputsAt(ctx context.Context, d *common.Deps, now time.Time) followInputs {
	get := func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	in := followInputs{
		Replica:          get("sync.primary_url") != "",
		This:             autoUpdateBuildVersion(),
		Target:           followTarget(ctx, d),
		AutoEnabled:      get(keyAutoUpdateEnabled),
		ChecksOn:         updates.Enabled(),
		Busy:             d.Engine != nil && tillRestartBlocker(d) != "",
		AttemptedThisRun: followRun.get(),
		LastAttempted:    get(keyFollowAttempted),
		LastError:        get(keyFollowError),
		Policy:           followPolicyOf(get(keyFleetFollow)),
	}
	if in.Policy == followPolicyNightly {
		_, hhmm := autoUpdateSchedule(get)
		in.InNightlySlot, in.SlotDate = autoUpdateSlot(now, hhmm, autoUpdateJitter(ctx, d))
		in.LastNightlySlot = get(keyAutoUpdateLastAttempt)
	} else if at, ok := followJitterWait.deadline(normVersion(in.Target)); ok {
		in.JitterDue = !now.Before(at)
	}
	if forced := followForced.get(); forced != "" {
		if forced == normVersion(in.Target) {
			in.Forced = true
		} else {
			// The main till has moved on since the press: that target is
			// gone, so the press is spent rather than kept forever.
			followForced.set("")
		}
	}
	// Supported() probes the disk (a temp file in the exe dir and the cwd)
	// and the chip polls every 5 s on every till: only ask when a replica is
	// actually behind its main till (ut-docs#2738 review).
	if followBehind(in) {
		in.Supported = autoUpdateSupported()
	}
	return in
}

// followTick runs one follow decision; autoUpdateTick sends a replica here
// instead of the nightly path. The attempt is recorded BEFORE applying (in
// memory and per-till), so neither a failure nor a crash mid-download can
// turn into a download loop.
func followTick(ctx context.Context, d *common.Deps, now time.Time) {
	in := followInputsAt(ctx, d, now)
	followStageTick(ctx, in, now)
	act, why := followDecision(in)
	if why == "jitter_wait" {
		// First time this target gets this far: draw its random wait, then
		// look again, so a 0 s wait acts in this very tick.
		followJitterWait.armIfNone(normVersion(in.Target), now.Add(followJitterDelay()))
		in = followInputsAt(ctx, d, now)
		act, _ = followDecision(in)
	}
	if !act {
		return
	}
	target := normVersion(in.Target)
	if !in.Forced && fileNotReady(target) {
		return // no attempt is spent: the hourly check says when the file is there
	}
	followRun.set(target)
	if in.SlotDate != "" {
		// Same per-till key and BEFORE-apply order as the main till's
		// nightly path: one attempt per slot, even across a restart.
		_ = d.Settings.Set(ctx, keyAutoUpdateLastAttempt, in.SlotDate)
	}
	_ = d.Settings.Set(ctx, keyFollowAttempted, target)
	_ = d.Settings.Set(ctx, keyFollowError, followApplying)
	if in.Forced {
		followForced.set("") // one attempt per press; after the lines above, which the Power panel then reads
	}
	logging.L().Infof("auto-update: following the main till to v%s", target)
	u := updateStop.guard(ctx, autoUpdateIdle(d))
	u.beginIfFree()
	err := followInstall(u.ctx, target, u.idle)
	u.end()
	if err != nil && u.wasStopped() {
		// Not a failure. followRun keeps the target, so it does not start again
		// by itself before a restart or a press; the next night only with
		// update.fleet_follow = nightly.
		_ = d.Settings.Set(ctx, keyFollowAttempted, "")
		_ = d.Settings.Set(ctx, keyFollowError, "")
		logging.L().Infof("auto-update: following the main till to v%s was stopped at the till", target)
		return
	}
	if err != nil {
		_ = d.Settings.Set(ctx, keyFollowError, "failed:"+followErrorCode(err))
		logging.L().Errorf("auto-update: following the main till to v%s: %v", target, err)
		if errors.Is(err, selfupdate.ErrFileMissing) {
			// The release came out before this till's file (ut-docs#8981):
			// try this target again in an hour, not only after a restart.
			followRun.set("")
			followJitterWait.rearm(target, now.Add(followFileRetry))
		}
		return
	}
	_ = d.Settings.Set(ctx, keyFollowError, "")
}

// followErrorCode shortens an ApplyVersion error to the code stored as
// failed:<code> (the full error goes to the log).
func followErrorCode(err error) string {
	if errors.Is(err, selfupdate.ErrUnsupported) {
		return "unsupported"
	}
	if errors.Is(err, updates.ErrNewerData) { // ut-docs#6958
		return "newer_data"
	}
	if errors.Is(err, selfupdate.ErrFileMissing) { // ut-docs#8981
		return "no_archive"
	}
	// Before the substring cases: the text names checksums.txt (ADR-0178).
	if errors.Is(err, selfupdate.ErrSignature) {
		return "signature"
	}
	var netErr *url.Error
	msg := err.Error()
	switch {
	case errors.As(err, &netErr):
		return "network"
	case errors.Is(err, selfupdate.ErrApplyInProgress):
		return "busy"
	case strings.Contains(msg, "checksum"):
		return "checksum"
	case strings.HasPrefix(msg, "releases API"):
		return "release"
	case strings.HasPrefix(msg, "download"):
		return "download"
	}
	return "install"
}

// followInstall installs the main till's version: the copy already staged
// when it is exactly that version (no network), else a download as before.
// A staged copy that fails its checks is removed by the install, so the
// release is fetched afresh.
func followInstall(ctx context.Context, target string, idle func() bool) error {
	if autoUpdateStagedVersion() != target {
		return autoUpdateApplyVersion(ctx, target, idle)
	}
	err := autoUpdateInstallStaged(ctx, idle)
	if err != nil && ctx.Err() == nil && autoUpdateStagedVersion() == "" && !errors.Is(err, selfupdate.ErrApplyInProgress) {
		return autoUpdateApplyVersion(ctx, target, idle)
	}
	return err
}
