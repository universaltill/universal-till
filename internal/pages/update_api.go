package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate/apkprefetch"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// Unattended auto-update (ut-docs#79). The hard parts (release check, verify
// + swap + re-exec) already exist below/in selfupdate; this adds a settings
// toggle + time-of-day schedule so Apply can run without a human clicking
// "Update now" — same enable+HH:MM shape as the EOD scheduler (eod_api.go).
const (
	keyAutoUpdateEnabled     = "update.auto_enabled"
	keyAutoUpdateTime        = "update.auto_time"                    // local "HH:MM"
	keyAutoUpdateLastAttempt = data.AutoUpdateLastAttemptSettingsKey // "YYYY-MM-DD", per-till (never synced)
)

// Seams so tests can fake the scheduler's decisions without hitting the real
// GitHub API or calling the real selfupdate.Apply (which would try to re-exec
// the test binary) — same hermetic-test convention as selfupdate's own seams.
var (
	autoUpdateCurrent   = updates.Current
	autoUpdateCheckNow  = updates.CheckNow
	autoUpdateSupported = selfupdate.Supported
	// androidInstallCheckNow: the freshness re-check for the Android install
	// endpoint (ut-docs#1545). A seam so a test can exercise both answers
	// without reaching the GitHub API.
	androidInstallCheckNow = updates.CheckNow
	autoUpdateApply        = func(ctx context.Context, idle func() bool) error {
		return selfupdate.ApplyVersionWhenIdle(ctx, "", idle)
	}
	// updateStatusFn backs GET /api/update/status (ut-docs#2759).
	updateStatusFn = selfupdate.CurrentStatus
	// autoUpdateBuildVersion is buildinfo.Version, but the manual Update-now
	// button's own handler (`POST /api/update/apply`, above) does NOT use
	// this seam or the guard built on it -- an explicit user action stays
	// available even on a dev build; only the unattended scheduler defers.
	autoUpdateBuildVersion = func() string { return buildinfo.Version }
	// updateApplyCheckNow is POST /api/update/apply's freshness re-check.
	updateApplyCheckNow = updates.CheckNow
	// updateApplyPrepare and updateApplySupported are POST /api/update/apply's
	// install start and its support gate (ut-docs#7793, #7799): seams so a
	// test can fake each step's failure without a real install.
	updateApplyPrepare = selfupdate.PrepareApply
	// updateInstallStagedPrepare is "Install now" when a download is waiting
	// (ut-docs#8493): no second download.
	updateInstallStagedPrepare = selfupdate.PrepareInstallStaged
	updateApplySupported       = selfupdate.Supported
	// updateProgressFn backs the progress fields of GET /api/update/status.
	updateProgressFn = selfupdate.CurrentProgress
	// updateApplyBgCtx / updateApplyWG: the manual apply outlives its request,
	// so it runs on app.Run's background context and is joined by its drain
	// (set by setUpdateApplyBackground in Init; ut-docs#7799).
	updateApplyBgCtx = context.Background()
	updateApplyWG    *sync.WaitGroup
	// updateCheckNow backs Settings' POST /api/update/check.
	updateCheckNow = updates.CheckNow
	// autoUpdateGOOS is runtime.GOOS for the stuck decision (ut-docs#2733).
	autoUpdateGOOS = runtime.GOOS
	// autoUpdatePrefetcher is the Android shell's prefetch bridge, nil when
	// none is registered (ut-docs#6551).
	autoUpdatePrefetcher = apkprefetch.RegisteredPrefetcher
	// autoUpdateInstallUnwritable: the .deb-fixable cause (ut-docs#2733).
	autoUpdateInstallUnwritable = selfupdate.LinuxInstallUnwritable
	// GET /api/update/notes (ut-docs#3940): the cached release status, the
	// lazy release-notes download, and whether a website link is actionable
	// on this OS — seams so tests never reach the network.
	updateNotesCurrent      = updates.Current
	updateIncomingNotes     = updates.IncomingNotes
	updateNotesDownloadLink = selfupdate.DownloadLinkActionableNow
)

// autoUpdateWindow bounds how late a catch-up can still fire. eodDue's
// unbounded "any time >= hhmm today" is fine for a Z-report (generating one
// late is harmless), but wrong here: an unbounded check means a till switched
// off overnight and booted at opening time would auto-update — and restart
// itself — minutes into trading, exactly what scheduling a time-of-day exists
// to avoid (ut-docs#79 review, BLOCKING-1). Missing the window entirely means
// waiting for tomorrow's, not "whenever the till next happens to be on."
const autoUpdateWindow = 30 * time.Minute

// Unattended updates are ON by default, nightly (product owner, ut-docs#2726):
// a till nobody switched on never moved, so the fleet drifted across versions.
// An unset update.auto_enabled means on; an explicit "false" is the shop's
// choice and is kept. The default slot is a quiet local hour, and every till
// adds its own stable 0–30 min offset so a fleet does not hit the releases
// API (and restart) all at the same minute.
const (
	autoUpdateDefaultTime = "03:00"
	autoUpdateMaxJitter   = 30 * time.Minute
)

// autoUpdateJitter is a seam so tick tests can pin the per-till offset.
var autoUpdateJitter = defaultAutoUpdateJitter

// autoUpdateSchedule resolves the effective (enabled, HH:MM) from the stored
// settings. A replica (sync.primary_url set) reads OFF while the setting is
// unset: a replica that updates to latest while its main till cannot (a
// portable Windows main till, an unwritable .deb) would run ahead of it indefinitely.
// Since ut-docs#2738 a replica never runs the nightly path at all — it
// follows its main till's exact version (followTick), and since
// ut-docs#2949 its Settings page says so instead of showing this value.
func autoUpdateSchedule(get func(string) string) (enabled bool, hhmm string) {
	hhmm = strings.TrimSpace(get(keyAutoUpdateTime))
	if hhmm == "" {
		hhmm = autoUpdateDefaultTime
	}
	// Only the two values the save handler writes mean anything; any other
	// (hand-edited) value fails safe to off.
	switch strings.TrimSpace(get(keyAutoUpdateEnabled)) {
	case "true":
		return true, hhmm
	case "":
		// Same role rule as discovery.RoleCheckFromSettings / Deps.SyncPrimaryURL:
		// an empty sync.primary_url is a main or standalone till.
		return strings.TrimSpace(get("sync.primary_url")) == "", hhmm
	default:
		return false, hhmm
	}
}

// autoUpdateJitterFor maps a per-till seed onto a stable whole-minute offset
// in [0, autoUpdateMaxJitter).
func autoUpdateJitterFor(seed string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	return time.Duration(h.Sum32()%uint32(autoUpdateMaxJitter/time.Minute)) * time.Minute
}

// defaultAutoUpdateJitter seeds the offset from a value that really is this
// till's own: sync.till_id first (set per replica at join, and sync.* never
// replicates), then marketplace.device_id (a main/standalone till has no
// till id; on a replica the device id is overwritten by the main till's on
// the next admin sync, so it can't come first), then the hostname on a till
// that never registered. Computed, not stored: the update.* settings
// replicate shop-wide, so a stored offset would be copied onto every till.
func defaultAutoUpdateJitter(ctx context.Context, d *common.Deps) time.Duration {
	seed := ""
	if d.Settings != nil {
		for _, k := range []string{"sync.till_id", "marketplace.device_id"} {
			if v, _, _ := d.Settings.Get(ctx, k); strings.TrimSpace(v) != "" {
				seed = k + "=" + strings.TrimSpace(v)
				break
			}
		}
	}
	if seed == "" {
		host, _ := os.Hostname()
		seed = "host=" + host
	}
	return autoUpdateJitterFor(seed)
}

// autoUpdateSlot reports whether now falls in the window that opens at
// hhmm+offset, and the date that slot belongs to. Minutes-of-day arithmetic
// modulo 24h, so a window that crosses midnight (23:50, or 23:45 plus an
// offset) still opens and closes where it should; the slot date is the date
// the window OPENED on, so the half after midnight is not mistaken for a new
// day's slot.
func autoUpdateSlot(now time.Time, hhmm string, offset time.Duration) (inWindow bool, slotDate string) {
	sched, err := time.Parse("15:04", hhmm)
	if err != nil {
		return false, ""
	}
	const day = 24 * 60
	start := (sched.Hour()*60 + sched.Minute() + int(offset/time.Minute)) % day
	cur := now.Hour()*60 + now.Minute()
	elapsed := (cur - start + day) % day
	if time.Duration(elapsed)*time.Minute >= autoUpdateWindow {
		return false, ""
	}
	return true, now.Add(-time.Duration(elapsed) * time.Minute).Format("2006-01-02")
}

// followNightlyWindow is the window autoUpdateSlot opens for hhmm+offset, as
// HH:MM start and end (modulo 24h), for the Settings page. ok is false when
// hhmm is not a valid time. It shares autoUpdateWindow with autoUpdateSlot.
func followNightlyWindow(hhmm string, offset time.Duration) (from, to string, ok bool) {
	sched, err := time.Parse("15:04", hhmm)
	if err != nil {
		return "", "", false
	}
	const day = 24 * 60
	start := (sched.Hour()*60 + sched.Minute() + int(offset/time.Minute)) % day
	end := (start + int(autoUpdateWindow/time.Minute)) % day
	return fmt.Sprintf("%02d:%02d", start/60, start%60), fmt.Sprintf("%02d:%02d", end/60, end%60), true
}

// autoUpdateDue is the pure schedule decision: enabled, a valid HH:MM whose
// window [hhmm+offset, hhmm+offset+autoUpdateWindow) now falls in, and that
// slot not already attempted (success or failure — at most once per day,
// mirrors eodDue's alreadyDone gate).
func autoUpdateDue(now time.Time, enabled bool, hhmm string, offset time.Duration, lastAttempt string) bool {
	if !enabled || !eodTimeRe.MatchString(hhmm) {
		return false
	}
	in, slotDate := autoUpdateSlot(now, hhmm, offset)
	return in && lastAttempt != slotDate
}

// autoUpdateTick runs one scheduler decision for the given wall-clock time.
// It reads cached updates.Current() first (no network) so a disabled/not-
// yet-available day is a free no-op on every 30s tick; only once due AND
// cached-available does it check the basket (an unattended restart mid-sale
// silently destroys the in-memory basket — ut-docs#79 review, BLOCKING-2 —
// so it defers rather than fires, without spending today's window), then
// record the day's attempt and re-check freshness (updates.CheckNow) before
// actually calling Apply — the same staleness guard the manual "Update now"
// button already uses (Current() can be up to 24h stale by design). Apply
// itself refuses a second concurrent caller (selfupdate.applyMu), so this
// never races the manual button.
//
// Android prefetches the APK at any time, then commits a prepared install
// session in the nightly window after the same no-open-work gate.
func autoUpdateTick(ctx context.Context, d *common.Deps, now time.Time) {
	get := func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	setAutoUpdateStuck(autoUpdateStuckWith(get, now))
	// A replica follows its main till's exact version instead (ut-docs#2738):
	// the nightly "latest" could run it ahead of its main till.
	if get("sync.primary_url") != "" {
		followTick(ctx, d, now)
		return
	}
	enabled, hhmm := autoUpdateSchedule(get)
	lastAttempt := get(keyAutoUpdateLastAttempt)
	offset := autoUpdateJitter(ctx, d)
	publishStagedChip(enabled, hhmm, offset, lastAttempt, now)
	// Android asks the shell for the APK at any time, then tries its prepared
	// install session in the nightly window (ut-docs#8493 slice 4).
	if selfupdate.InstallBridgeAvailable(autoUpdateGOOS) {
		androidPrefetchTick(ctx, enabled, now)
		androidNightInstallTick(ctx, d, now, enabled, hhmm, offset, lastAttempt)
		return
	}
	// ut-docs#8493: download at any time, also mid-sale; install only below.
	staging := autoUpdateStageTick(ctx, enabled, now)
	staged := ""
	asked := updateAsked.Load() // "Update now" from my. (ut-docs#8963): any hour, updates off too
	if enabled || asked {
		staged = autoUpdateStagedVersion()
	}
	due := autoUpdateDue(now, enabled, hhmm, offset, lastAttempt)
	if !due && !asked {
		return
	}
	if !asked && !autoUpdateCurrent().Available && staged == "" {
		return
	}
	if !autoUpdateSupported() {
		return
	}
	// A "dev" build is a developer/hotfix build (ldflags -X never stamped a
	// real version) — unattended self-replacement of it is never the right
	// default, whatever the reason it ended up unstamped (ut-docs#369). The
	// manual "Update now" button is a separate handler and stays available.
	if autoUpdateBuildVersion() == "dev" {
		return
	}
	// Both engines (ut-docs#449): the kiosk basket is a separate instance
	// from the cashier's, so an unattended update mid-kiosk-order must be
	// blocked too, not just a cashier's mid-sale basket. Since ADR-0103
	// (ut-docs#2261) a table-QR guest's basket counts too. autoUpdateBusy
	// (update_follow.go) is shared with the replica follow (ut-docs#2738);
	// tillRestartBlocker adds payments, the signing device and an end of day.
	if tillRestartBlocker(d) != "" {
		return
	}
	// A running download keeps today's slot: a later tick in the window
	// installs it, else the next window does. Never outside one.
	if staging {
		return
	}
	// Mark the attempt BEFORE calling Apply so a failure (or a stale-cache
	// miss below) never retries twice in one day — repeated large downloads
	// on failure would be wasteful/aggressive.
	updateAsked.Store(false)
	if due {
		_, slotDate := autoUpdateSlot(now, hhmm, offset)
		_ = d.Settings.Set(ctx, keyAutoUpdateLastAttempt, slotDate)
	}
	if staged != "" {
		installStagedRelease(ctx, staged, autoUpdateIdle(d))
		return
	}
	st := autoUpdateCheckNow(ctx)
	if !st.Available {
		return
	}
	if err := autoUpdateApply(ctx, autoUpdateIdle(d)); err != nil {
		logging.L().Errorf("auto-update: %v", err)
	}
}

// autoUpdateStuckFor decides whether this till's nightly auto-update is
// silently stuck (ut-docs#2733): a linux main/standalone till with auto-update
// effectively on and an update waiting, whose install folder its service user
// can't write (the .deb postinstall chown, ut-docs#151), so Supported() is
// false and autoUpdateTick skips every night. A replica is excluded — its
// follow chip already reports an unsupported install (ut-docs#2738) — and so
// are other platforms, whose chips already offer their own remedy.
// unwritable is selfupdate.LinuxInstallUnwritable (not !Supported(): an apt
// /usr install is unsupported for a reason a .deb reinstall doesn't fix); it
// is called only when every cheap input says yes, because it probes the disk.
func autoUpdateStuckFor(goos string, enabled, available, replica bool, unwritable func() bool) bool {
	if goos != "linux" || !enabled || !available || replica {
		return false
	}
	return unwritable()
}

// autoUpdateUnwritableTTL bounds how often the scheduler's 30 s tick re-probes
// the install folder (two temp-file writes on an SD card): a fix or a breakage
// shows up on the chip within this long. Settings' Check now probes fresh.
const autoUpdateUnwritableTTL = 10 * time.Minute

var autoUpdateUnwritableCache struct {
	sync.Mutex
	at    time.Time
	value bool
}

// cachedInstallUnwritable is autoUpdateInstallUnwritable at most once per TTL.
func cachedInstallUnwritable(now time.Time) bool {
	c := &autoUpdateUnwritableCache
	c.Lock()
	defer c.Unlock()
	if c.at.IsZero() || now.Sub(c.at) >= autoUpdateUnwritableTTL || now.Before(c.at) {
		c.value, c.at = autoUpdateInstallUnwritable(), now
	}
	return c.value
}

// autoUpdateStuckWith is autoUpdateStuckFor over this till's settings and the
// cached release status. A "dev" build never auto-applies (ut-docs#369), so
// it is never "stuck" either.
func autoUpdateStuckWith(get func(string) string, now time.Time) bool {
	if autoUpdateBuildVersion() == "dev" {
		return false
	}
	enabled, _ := autoUpdateSchedule(get)
	return autoUpdateStuckFor(autoUpdateGOOS, enabled, autoUpdateCurrent().Available,
		get("sync.primary_url") != "", func() bool { return cachedInstallUnwritable(now) })
}

// StartAutoUpdateScheduler runs the background unattended-update loop (docs:
// ut-docs#79). Same 30s-ticker shape as StartEODScheduler. wg registers the
// loop with app.Run's shutdown drain (ut-docs#153) — the caller must pass
// bgCtx (not ctx), same requirement as StartCloudSync. Joining this one
// matters more than most: autoUpdateTick can call selfupdate.Apply, which
// renames the binary/web assets, so an unjoined shutdown mid-swap has a
// narrow window to leave the install half-applied.
func StartAutoUpdateScheduler(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	wg.Add(1)
	updateStage.mu.Lock()
	updateStage.wg = wg
	updateStage.mu.Unlock()
	go func() {
		defer logging.RecoverAndLog("pages.autoUpdateScheduler")
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				autoUpdateTick(ctx, d, time.Now())
			case <-followKick:
				// An "Update now" from the main till (ut-docs#2945): run
				// the tick now on this same goroutine, so a press never
				// races an attempt already in progress.
				autoUpdateTick(ctx, d, time.Now())
			}
		}
	}()
}

// updateUnavailableHTML renders the status line for "a newer version exists but
// in-app apply can't run on this install". On Windows and macOS a download
// link is actionable — both are windowed desktop OSes with a browser, so a
// user who can't self-update (Windows: a portable zip; macOS: an
// Intel Mac, ut-docs#18 — no Intel .dmg is ever published) can still get the
// new version themselves. On a unix kiosk a website link is a dead end —
// fullscreen with no way out and no installer to run — so it states the
// situation plainly with no link (board ut-docs#147). A correctly provisioned
// kiosk never reaches here: selfupdate.Supported() is true for a
// service-writable install, so the inline Apply button is shown instead.
func updateUnavailableHTML(locale, latest, goos string) string {
	// ut-docs#1246: Android can never self-swap — the Go core ships as a
	// native library inside the APK and only the package installer may
	// replace an app's own code (an OS guarantee, not a gap here). But the
	// native shell CAN drive that installer, so this is not the dead end the
	// generic branch below describes.
	//
	// ut-docs#4312: a BUTTON wired to the one shared install flow
	// (web/public/android-update.js, [data-android-update-install]) — the same
	// POST /api/update/android-install + bridge sequence as the status-bar
	// chip and the Settings form. It was a link to /settings#android-update
	// (ut-docs#1534), which is the page this answer renders on, so tapping
	// "Download" started nothing. The markup itself never calls the bridge:
	// the shared flow does, only after the server has authorised the caller,
	// and the bridge takes NO url (MainActivity.KioskBridge.installUpdate), so
	// nothing here can steer what gets installed.
	if selfupdate.InstallBridgeAvailable(goos) {
		at := func(key string) string { return html.EscapeString(httpx.T(locale, key)) }
		return fmt.Sprintf(`<span>⬆ %s v%s — <button type="button" class="btn secondary" data-android-update-install data-testid="android-update-install"`+
			` data-downloading="%s" data-progress="%s" data-installing="%s" data-retry="%s" data-again="%s"`+
			` data-failed="%s" data-locked="%s" data-uptodate="%s" data-nobridge="%s" data-busy="%s" data-downloaded="%s">%s</button></span>`,
			at("status.update_available"),
			html.EscapeString(latest),
			at("settings.update.android.downloading"),
			at("settings.update.android.progress"),
			at("settings.update.android.installing"),
			at("settings.update.android.retry"),
			at("settings.update.android.install_again"),
			at("settings.update.android.failed"),
			at("auth.error.locked"),
			at("settings.update.up_to_date"),
			at("settings.update.android.no_bridge"),
			at("settings.update.android.busy"),
			html.EscapeString(fmt.Sprintf(httpx.T(locale, "settings.update.android.downloaded"), latest)),
			at("settings.update.download"))
	}
	if selfupdate.DownloadLinkActionable(goos) {
		// target="_blank": a plain same-window navigation is a dead end in
		// the WebView2 desktop shell (cmd/unitill-desktop/webview_fallback.go
		// has no NewWindowRequested handler) — ut-docs#159.
		return fmt.Sprintf(`<span>⬆ %s v%s — <a href="https://www.universaltill.com/download" rel="noopener" target="_blank">%s</a></span>`,
			html.EscapeString(httpx.T(locale, "status.update_available")),
			html.EscapeString(latest),
			html.EscapeString(httpx.T(locale, "settings.update.download")))
	}
	return fmt.Sprintf(`<span>⬆ %s v%s — %s</span>`,
		html.EscapeString(httpx.T(locale, "status.update_available")),
		html.EscapeString(latest),
		html.EscapeString(httpx.T(locale, "settings.update.unavailable_here")))
}

// androidUpdateSessionAuthorizes reports whether POST
// /api/update/android-install would accept this caller on their session alone,
// with no manager PIN (ut-docs#1537). The ONE owner of that decision — the
// handler calls it too, so the Settings page cannot render a PIN-less button
// the endpoint will then refuse, or hide a PIN field it is about to demand.
//
// Fails closed on every uncertainty: no settings store, an unreadable
// display.mode, self-order mode, or a caller without plugin_management.
func androidUpdateSessionAuthorizes(d *common.Deps, r *http.Request) bool {
	if !powerPINRequired(r.Context(), d) {
		if d.Settings == nil {
			return false
		}
		mode, _, err := d.Settings.Get(r.Context(), "display.mode")
		user, ok := auth.FromContext(r.Context())
		return err == nil && mode != "self_order" && ((ok && user.ID != "" && user.Role != "kiosk" && user.Role != "board") || (!ok && auth.Disabled(os.Getenv("UT_AUTH"))))
	}
	if !canPerform(d, r, "plugin_management") {
		return false
	}
	if d.Settings == nil {
		return false
	}
	mode, _, err := d.Settings.Get(r.Context(), "display.mode")
	if err != nil {
		return false
	}
	return mode != "self_order"
}

// setupAndroidInstallHTML is the wizard's "update before continuing?" prompt
// on Android: button, progress line, and the one-time permission guidance
// Settings shows (same texts), driven by web/public/android-update.js.
func setupAndroidInstallHTML(locale, latest string) string {
	t := func(key string) string { return html.EscapeString(httpx.T(locale, key)) }
	return fmt.Sprintf(`<div class="setup-update-banner" data-android-setup-update data-downloading="%s" data-progress="%s" data-installing="%s" data-retry="%s" data-again="%s" data-downloaded="%s" data-allowdenied="%s" data-nobridge="%s"><p>%s (v%s)</p><button type="button" class="btn primary" data-android-setup-install>%s</button><p data-android-setup-msg role="status" aria-live="polite"></p><div class="notice-block-warn" data-android-setup-allow hidden><strong>%s</strong><p>%s</p><button type="button" class="btn" data-android-setup-open>%s</button></div></div>`,
		t("settings.update.android.downloading"),
		t("settings.update.android.progress"),
		t("settings.update.android.installing"),
		t("settings.update.android.retry"),
		t("settings.update.android.install_again"),
		html.EscapeString(fmt.Sprintf(httpx.T(locale, "settings.update.android.downloaded"), latest)),
		t("settings.update.android.allow_still_denied"),
		t("settings.update.android.no_bridge"),
		t("setup.update.prompt"),
		html.EscapeString(latest),
		t("status.update_now"),
		t("settings.update.android.allow_title"),
		t("settings.update.android.allow_body"),
		t("settings.update.android.allow_open"))
}

// setupUnavailableHTML is updateUnavailableHTML for the FIRST-BOOT WIZARD,
// where /settings does not yet exist as a destination: there is no manager
// account to authorise with, and internal/auth/middleware.go bounces the
// route to /login, which throws away the Alpine wizard's step state
// (ut-docs#1534 review, finding 3 — a regression introduced by making the
// Android link absolute: as a bare "#android-update" fragment it had been an
// inert no-op here, so the harm was invisible).
//
// Android therefore installs from this very button, never through /settings:
// web/public/android-update.js runs the native installer (which takes no URL
// and which Android itself asks to confirm). No manager exists yet, so there
// is no PIN to ask for, the same first-boot rule as POST
// /api/setup/update-apply. Every other platform is unchanged.
func setupUnavailableHTML(locale, latest, goos string) string {
	if selfupdate.InstallBridgeAvailable(goos) {
		return setupAndroidInstallHTML(locale, latest)
	}
	return updateUnavailableHTML(locale, latest, goos)
}

// registerUpdateAPI exposes the manager-gated in-app updater. It downloads the
// latest release, verifies its checksum, swaps the binary + web assets, and
// re-execs for any install whose tree is writable by the running user
// (archive installs, and .deb installs whose postinstall chowns the tree to
// the service user — ut-docs#151); a Windows installer install runs the signed
// installer through a detached helper (ut-docs#160), and a non-writable install
// or a portable Windows zip falls back to a plain reinstall.
// respondUpdateApply writes the { "data": …, "error": null|"…" } envelope
// universal-till/CLAUDE.md mandates (ut-docs#387) for POST /api/update/apply.
// Package-level (not a closure inside the handler) so a test can call it
// directly against a real ResponseRecorder instead of a copy of its body —
// a copied closure would pass even if this one drifted (ut-docs#387 review).
func respondUpdateApply(w http.ResponseWriter, status int, ok bool, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if ok {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"message": msg}, "error": nil})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": msg})
}

// respondUpdateApplyCurrent is respondUpdateApply's "already up to date"
// case — see respondUpdateApply's own doc comment for why this is
// package-level rather than a handler-local closure.
func respondUpdateApplyCurrent(w http.ResponseWriter, locale string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"already_current": true,
			"message":         httpx.T(locale, "status.update_uptodate") + " (v" + buildinfo.Version + ")",
		},
		"error": nil,
	})
}

// setUpdateApplyBackground hands the manual apply app.Run's background
// context and drain, so a shutdown waits for a mid-swap apply.
func setUpdateApplyBackground(bgCtx context.Context, wg *sync.WaitGroup) {
	updateApplyBgCtx, updateApplyWG = bgCtx, wg
}

// respondUpdateApplyStarted is the answer for POST /api/update/apply once the
// install runs in the background (202). It names the version being installed
// so the status bar reloads only once exactly that version answers
// (ut-docs#2759, #7799).
func respondUpdateApplyStarted(w http.ResponseWriter, locale, version string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data":  map[string]any{"started": true, "message": httpx.T(locale, "status.update_checking"), "version": version},
		"error": nil,
	})
}

// updateApplyErrorKey maps an apply error to the i18n key shown to the
// operator (ut-docs#5274). It reuses followErrorCode so there is one
// classifier; anything unrecognised — including errors from other packages —
// gets the generic message, never its own text.
func updateApplyErrorKey(err error) string {
	// ut-docs#7793: a step that gave up on a slow or blocked network says
	// which step it was. A refusal (403, bad tag) is not transient and keeps
	// the generic keys below.
	var se *selfupdate.StepError
	if errors.As(err, &se) && se.Transient {
		switch se.Step {
		case selfupdate.StepRelease:
			return "settings.update.error.release_unreachable_plural"
		case selfupdate.StepChecksums:
			return "settings.update.error.checksums_unreachable_plural"
		case selfupdate.StepDownload:
			return "settings.update.error.download_unreachable_plural"
		}
	}
	switch followErrorCode(err) {
	case "unsupported":
		return "settings.update.unavailable_here"
	case "busy":
		return "settings.update.error.busy"
	case "network", "release":
		return "settings.update.check_failed"
	case "checksum", "signature":
		return "settings.update.error.verify_failed"
	case "newer_data":
		return "settings.update.error.newer_data"
	case "no_archive":
		return "settings.update.error.not_ready"
	}
	return "settings.update.error.failed"
}

// updateRetryHint says which "what happens next" sentence is true for this
// till (ut-docs#7793): the nightly retry only when the nightly path will run.
type updateRetryHint struct {
	nightly  bool
	from, to string
}

// updateApplyRetryHint decides the hint exactly as autoUpdateTick decides to
// run: a replica never runs the nightly path, a disabled schedule or a dev
// build is skipped by it, and the window includes this till's own jitter.
func updateApplyRetryHint(ctx context.Context, d *common.Deps) updateRetryHint {
	if d == nil || d.Settings == nil {
		return updateRetryHint{}
	}
	get := func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	if get("sync.primary_url") != "" {
		return updateRetryHint{}
	}
	enabled, hhmm := autoUpdateSchedule(get)
	if !enabled || autoUpdateBuildVersion() == "dev" {
		return updateRetryHint{}
	}
	from, to, ok := followNightlyWindow(hhmm, autoUpdateJitter(ctx, d))
	if !ok {
		return updateRetryHint{}
	}
	return updateRetryHint{nightly: true, from: from, to: to}
}

// updateApplyErrorText is the operator's message for an apply error: the key
// from updateApplyErrorKey, and for the three unreachable-step keys the try
// count plus the truthful retry sentence.
func updateApplyErrorText(locale string, err error, hint updateRetryHint) string {
	key := updateApplyErrorKey(err)
	var se *selfupdate.StepError
	if !strings.HasSuffix(key, "_unreachable_plural") || !errors.As(err, &se) {
		return httpx.T(locale, key)
	}
	text := httpx.TM(locale, key, map[string]any{"count": se.Tries})
	if hint.nightly {
		return text + " " + fmt.Sprintf(httpx.T(locale, "settings.update.error.retry_nightly"), hint.from, hint.to)
	}
	return text + " " + httpx.T(locale, "settings.update.error.retry_manual")
}

// updateApplyErrorStatus is the HTTP status for a failed apply: 409 when
// another update is already being applied (a double press, logged at Info),
// or the release was refused as possibly older than the till's data
// (ut-docs#6958) or has no file for this till yet (ut-docs#8981), otherwise
// 502 — the release source or the install failed.
func updateApplyErrorStatus(err error) int {
	if c := followErrorCode(err); c == "busy" || c == "newer_data" || c == "no_archive" {
		return http.StatusConflict
	}
	return http.StatusBadGateway
}

// updateApplyAlreadyCurrent reports the race where the release moved under
// us and selfupdate found nothing newer. Matched by text because the sentinel
// would touch lines open PR #2285 edits; follow-up card sentinelizes it.
func updateApplyAlreadyCurrent(err error) bool {
	return err != nil && strings.Contains(err.Error(), "already on the latest version")
}

// respondUpdateApplyError logs the raw error once and answers with the
// translated message only (ut-docs#5274). 4xx logs at Info, 5xx at Error.
func respondUpdateApplyError(w http.ResponseWriter, r *http.Request, status int, key, logTag string, err error) {
	logUpdateApplyError(status, logTag, err)
	locale := httpx.ResolveLocale(w, r) // before WriteHeader: may set a cookie
	respondUpdateApply(w, status, false, httpx.T(locale, key))
}

// respondUpdateApplyErrorText is respondUpdateApplyError for a message the
// caller already built (ut-docs#7793: step messages carry a try count).
func respondUpdateApplyErrorText(w http.ResponseWriter, status int, text, logTag string, err error) {
	logUpdateApplyError(status, logTag, err)
	respondUpdateApply(w, status, false, text)
}

func logUpdateApplyError(status int, logTag string, err error) {
	if err == nil {
		return
	}
	if status >= http.StatusInternalServerError {
		logging.L().Errorf("[%s] %v", logTag, err)
	} else {
		logging.L().Infof("[%s] %v", logTag, err)
	}
}

// updateHeldBackHTML is the check result for a till on a test build whose
// data may be newer than the latest release (ut-docs#6958). Text carries the
// meaning; the glyph is decoration.
func updateHeldBackHTML(locale string) string {
	return fmt.Sprintf(`<span>ℹ %s (v%s)</span>`,
		html.EscapeString(httpx.T(locale, "settings.update.held_back")),
		html.EscapeString(buildinfo.Version))
}

// updateNotReadyHTML is the check result for a release without a file for this
// till's system, for now or for good (ut-docs#8981).
func updateNotReadyHTML(locale string, st updates.Status) string {
	key := "settings.update.not_ready"
	if st.NoFile {
		key = "settings.update.no_file"
	}
	return fmt.Sprintf(`<span>ℹ %s</span>`,
		html.EscapeString(fmt.Sprintf(httpx.T(locale, key), st.Latest)))
}

// updateNotReadyErrorKey is the same as the answer to an install request.
func updateNotReadyErrorKey(st updates.Status) string {
	if st.NoFile {
		return "settings.update.error.no_file"
	}
	return "settings.update.error.not_ready"
}

func registerUpdateAPI(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/update/apply", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		if !canPerform(d, r, "plugin_management") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		if !updateApplySupported() {
			respondUpdateApplyError(w, r, http.StatusBadRequest, updateApplyErrorKey(selfupdate.ErrUnsupported), "update_apply", selfupdate.ErrUnsupported)
			return
		}
		// The install restarts the till: never under a sale, a payment, a
		// signature or an end of day (ut-docs#8701). Asked again by the
		// install itself before the swap and before the restart.
		if code := tillRestartBlocker(d); code != "" {
			respondUpdateApplyError(w, r, http.StatusConflict, powerMessageKey[code], "update_apply", nil)
			return
		}
		// Re-check freshness before applying, don't trust the button's
		// data-latest (baked from the status bar's cached updates.Current()
		// at the PAGE'S last render/boot, up to 24h stale by design — see
		// updates.Start's daily ticker). Without this, a till that's already
		// on the latest version (e.g. just self-updated, or a new release
		// landed after this page loaded but the running build is still
		// current) can be told to "update" to a version that isn't actually
		// newer — confirmed as a real user-visible bug 2026-07-28: the
		// status bar showed "Update now v0.2.40" while v0.2.41 was already
		// running. selfupdate.Apply has no equality guard of its own, so
		// this would silently re-download+reinstall the same build instead
		// of failing loudly, at best a wasted download, at worst whatever
		// state applyMacApp's helper hits redoing a swap it just did.
		st := updateApplyCheckNow(r.Context())
		if !st.Available && st.HeldBack { // ut-docs#6958: refusal, not "up to date"
			respondUpdateApplyError(w, r, http.StatusConflict, "settings.update.error.newer_data", "update_apply", nil)
			return
		}
		if st.NotReady || st.NoFile { // ut-docs#8981: not "up to date" either
			respondUpdateApplyError(w, r, http.StatusConflict, updateNotReadyErrorKey(st), "update_apply", nil)
			return
		}
		if !st.Available {
			respondUpdateApplyCurrent(w, locale)
			return
		}
		// The install runs in the background on app.Run's context (never the
		// request's) and the status endpoint reports it (ut-docs#7799).
		// PrepareApply takes the apply lock synchronously, so a busy answer
		// is race-free; run must be called exactly once.
		prepare := updateApplyPrepare
		if sv := autoUpdateStagedVersion(); sv != "" && sv == st.Latest {
			prepare = updateInstallStagedPrepare
		}
		run, err := prepare(updateApplyBgCtx, autoUpdateIdle(d))
		if err != nil {
			hint := updateApplyRetryHint(r.Context(), d)
			respondUpdateApplyErrorText(w, updateApplyErrorStatus(err), updateApplyErrorText(locale, err, hint), "update_apply", err)
			return
		}
		if updateApplyWG != nil {
			updateApplyWG.Add(1)
		}
		go func() {
			defer logging.RecoverAndLog("pages.updateApply")
			if updateApplyWG != nil {
				defer updateApplyWG.Done()
			}
			if err := run(); err != nil && !updateApplyAlreadyCurrent(err) {
				logUpdateApplyError(updateApplyErrorStatus(err), "update_apply", err)
			}
		}()
		respondUpdateApplyStarted(w, locale, st.Latest)
	})

	// ut-docs#2759: which version is running and whether an applied update
	// is still waiting for a restart. The status bar polls this after
	// "Update now" and reloads only once the new version answers — /healthz
	// is answered by the old process too. Same gate as apply.
	mux.HandleFunc("GET /api/update/status", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		if !canPerform(d, r, "plugin_management") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		locale := httpx.ResolveLocale(w, r) // before the first write: may set a cookie
		p := updateProgressFn()
		step, errText := string(p.Step), ""
		if p.Step == selfupdate.PhaseFailed {
			if updateApplyAlreadyCurrent(p.Err) {
				step = string(selfupdate.PhaseIdle)
			} else {
				errText = updateApplyErrorText(locale, p.Err, updateApplyRetryHint(r.Context(), d))
			}
		}
		done := p.BytesDone
		if p.BytesTotal > 0 && done > p.BytesTotal {
			done = p.BytesTotal
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": struct {
			selfupdate.Status
			Step       string `json:"step"`
			BytesDone  int64  `json:"bytes_done"`
			BytesTotal int64  `json:"bytes_total"`
			Attempt    int    `json:"attempt"`
			Retrying   bool   `json:"retrying"`
			Error      string `json:"error"`
		}{updateStatusFn(), step, done, p.BytesTotal, p.Attempt, p.Retrying, errText}, "error": nil})
	})

	// Manual "Check for updates" (Settings): one synchronous poll of the
	// releases API, answered as a swappable HTML snippet.
	// ut-docs#1246: authorises the Android in-app update behind a MANAGER PIN.
	//
	// The install itself is performed by the native shell
	// (MainActivity.KioskBridge.installUpdate), which must drop the kiosk pin
	// to let the package installer appear — Android silently refuses to start
	// a non-allowlisted activity from a pinned app. Dropping the pin is
	// exactly the capability exit-to-os guards, and the update chip lives in
	// base.html on EVERY page including the sale screen, so without this gate
	// any cashier could tap "Update" and walk the till straight out of kiosk
	// mode. Same shape and same reasoning as POST /api/settings/exit-to-os,
	// including rejecting a blank PIN BEFORE AuthorizeManager so it cannot
	// burn the device-wide failed-attempt budget (5 failures = 30s lockout)
	// that keypad login shares.
	//
	// Authorisation only: this returns nothing the page can install with, and
	// the bridge takes no URL. A caller who forges a success response gains
	// no ability to install anything of their choosing.
	mux.HandleFunc("POST /api/update/android-install", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		// ut-docs#1545: re-check freshness BEFORE authorising the actual
		// install. The desktop endpoint above has done this since
		// 2026-07-28, when the status bar was caught offering "Update now
		// v0.2.40" on a till already running v0.2.41; the Android endpoint
		// never learned it. The native bridge compares no versions — it just
		// fetches releases/latest — so without this an operator already on
		// the newest build spends a ~140MB download and is handed an
		// installer for the version they are running. Reported from the
		// pilot tablet: "even if there is no new version ... after 10~15
		// seconds it shows the download window."
		//
		// Ordered carefully (ut-docs#1545 review, second concurrent cycle
		// sweeping this PR, finding 6): the freshness check is an OUTBOUND
		// network call to the releases API, so it must not be reachable by
		// anyone who could not install anyway — a cashier tapping repeatedly
		// would otherwise burn the shop's unauthenticated GitHub rate budget
		// and starve the daily background check that keeps every till
		// current. But it must still come before AuthorizeManager, so a
		// correct manager PIN is never spent on a no-op.
		//
		// So: cheap local permission test first, network second, PIN last.
		_ = r.ParseForm()
		pin := strings.TrimSpace(r.Form.Get("manager_pin"))
		if pin == "" && !androidUpdateSessionAuthorizes(d, r) {
			respondUpdateApplyError(w, r, http.StatusForbidden, "settings.update.android.pin_needed", "update_android_install", nil)
			return
		}
		// ut-docs#6551: installing replaces the app process, which drops the
		// in-memory basket (cashier, kiosk or table-QR) or a shift close in
		// flight — the same gate the nightly update waits on. Before the
		// network freshness call and before AuthorizeManager, so a PIN is
		// never spent.
		if tillRestartBlocker(d) != "" {
			respondUpdateApplyError(w, r, http.StatusConflict, "settings.update.android.busy", "update_android_install", nil)
			return
		}
		if st := androidInstallCheckNow(r.Context()); !st.Available && st.HeldBack {
			respondUpdateApplyError(w, r, http.StatusConflict, "settings.update.error.newer_data", "update_android_install", nil)
			return
		} else if st.NotReady || st.NoFile { // ut-docs#8981
			respondUpdateApplyError(w, r, http.StatusConflict, updateNotReadyErrorKey(st), "update_android_install", nil)
			return
		} else if !st.Available {
			respondUpdateApplyCurrent(w, httpx.ResolveLocale(w, r))
			return
		}
		if pin == "" {
			// ut-docs#1537: no PIN offered. A signed-in manager on an
			// ORDINARY till may authorise from their session alone — the same
			// gate the desktop status-bar chip already uses (POST
			// /api/update/apply → canPerform), and for the same reason: they
			// have already proved who they are, and since ut-docs#1508 the app
			// does not pin itself at all outside self-order mode, so there is
			// no kiosk lock for this to release.
			//
			// In SELF-ORDER mode the pin is real and the session is not
			// trustworthy evidence: entering self-order never logs the till
			// out (ut-docs#1253), so the kiosk's own browser can still be
			// carrying a live manager cookie. Authorising from it would let a
			// customer standing at the machine tap the update chip and walk
			// the till out of its kiosk. There, the PIN stays mandatory.
			// display.mode is a server-side setting, so this decision is made
			// here rather than trusting the page to report whether it is
			// pinned.
			//
			// Already established above (the pre-check that gates the
			// network call); re-asked here so this branch stays readable on
			// its own and so the decision keeps exactly one owner.
			if androidUpdateSessionAuthorizes(d, r) {
				// settingsActorID, not a bare FromContext: with UT_AUTH
				// disabled canPerform returns true with NO user in context, so
				// a bare read writes actor_id NULL for a privileged action.
				// Same fallback every other manager-gated handler here uses.
				//
				// The payload distinguishes this from the PIN path, which
				// writes the same action name — an audit trail that cannot
				// tell "a manager typed a PIN" from "a manager's cookie was
				// live" is not much of an audit trail (review finding 4).
				now := time.Now().UTC().Format(time.RFC3339)
				_ = data.NewPOSRepo(d.Db).InsertAudit(r.Context(), nil, settingsActorID(r), "update", "android", "update_authorized", map[string]any{"via": "session"}, now, "")
				respondUpdateApply(w, http.StatusOK, true, httpx.T(httpx.ResolveLocale(w, r), "settings.update.android.authorized"))
				return
			}
			respondUpdateApplyError(w, r, http.StatusForbidden, "settings.update.android.pin_needed", "update_android_install", nil)
			return
		}
		if d.AuthSvc == nil {
			// Fail closed, same convention as canPerform elsewhere in this
			// package: no auth service wired means no way to prove manager.
			respondUpdateApplyError(w, r, http.StatusForbidden, "settings.update.android.pin_needed", "update_android_install", nil)
			return
		}
		approver, err := d.AuthSvc.AuthorizeManager(r.Context(), pin)
		if err != nil {
			status := http.StatusForbidden
			if errors.Is(err, auth.ErrLockedOut) {
				status = http.StatusTooManyRequests
			}
			key := "settings.update.android.pin_needed"
			if status == http.StatusTooManyRequests {
				key = "auth.error.locked"
			}
			respondUpdateApplyError(w, r, status, key, "update_android_install", err)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_ = data.NewPOSRepo(d.Db).InsertAudit(r.Context(), nil, approver.ID, "update", "android", "update_authorized", map[string]any{"via": "pin"}, now, "")
		respondUpdateApply(w, http.StatusOK, true, httpx.T(httpx.ResolveLocale(w, r), "settings.update.android.authorized"))
	})

	// ut-docs#3940: the incoming version's release notes, loaded into
	// Settings → Software update (hx-trigger="load") above the install
	// controls. Same gate as apply/check, checked before anything else so a
	// cashier's request never reaches the network. No update waiting → an
	// empty 200 (nothing to show). A failed download renders "Release notes
	// unavailable" — never an error status, and never in the way of Install.
	mux.HandleFunc("GET /api/update/notes", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		if !canPerform(d, r, "plugin_management") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		st := updateNotesCurrent()
		if !st.Available {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		view := map[string]any{"Notes": []releaseNoteView(nil), "ReleaseURL": ""}
		notes, err := updateIncomingNotes(r.Context(), st, locale, buildinfo.Version)
		if err != nil {
			logging.L().Debugf("update notes: %v", err)
			// The release page only where a website link leads somewhere
			// (Windows/macOS — not a unix kiosk, ut-docs#147), and only an
			// https one.
			if updateNotesDownloadLink() && strings.HasPrefix(st.URL, "https://") {
				view["ReleaseURL"] = st.URL
			}
		} else {
			view["Notes"] = releaseNoteViews(notes, locale)
		}
		httpx.RenderPartial("ui/partials/update_incoming_notes.html", view)(w, r)
	})

	mux.HandleFunc("POST /api/update/check", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		if !canPerform(d, r, "plugin_management") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		st := updateCheckNow(r.Context())
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case st.Latest == "":
			fmt.Fprintf(w, `<span>✗ %s</span>`, html.EscapeString(httpx.T(locale, "settings.update.check_failed")))
		case st.HeldBack: // ut-docs#6958: a release exists but is not offered
			fmt.Fprint(w, updateHeldBackHTML(locale))
		case st.NotReady || st.NoFile:
			fmt.Fprint(w, updateNotReadyHTML(locale, st))
		case !st.Available:
			fmt.Fprintf(w, `<span>✓ %s (v%s)</span>`,
				html.EscapeString(httpx.T(locale, "settings.update.up_to_date")),
				html.EscapeString(buildinfo.Version))
		case autoUpdateSupported():
			setAutoUpdateStuck(false) // ut-docs#2733: fixed since the last tick
			// The status-bar update button also appears on the next page
			// load; this inline one applies immediately.
			fmt.Fprintf(w, `<span>⬆ v%s — </span><button class="btn primary" data-own-error hx-post="/api/update/apply" hx-swap="none" hx-confirm="%s" data-confirm-ok="%s" data-confirm-tone="neutral">%s</button>`,
				html.EscapeString(st.Latest),
				html.EscapeString(httpx.T(locale, "settings.update.apply_confirm")),
				html.EscapeString(httpx.T(locale, "status.update_now")),
				html.EscapeString(httpx.T(locale, "status.update_now")))
		default:
			get := func(key string) string {
				if d.Settings == nil {
					return ""
				}
				v, _, _ := d.Settings.Get(r.Context(), key)
				return strings.TrimSpace(v)
			}
			// ut-docs#2733: auto-update is on but can never apply here —
			// say so and what to do, and refresh the status chip now
			// rather than on the scheduler's next tick.
			if enabled, _ := autoUpdateSchedule(get); autoUpdateBuildVersion() != "dev" &&
				autoUpdateStuckFor(autoUpdateGOOS, enabled, true, get("sync.primary_url") != "", autoUpdateInstallUnwritable) {
				setAutoUpdateStuck(true)
				fmt.Fprintf(w, `<span>⬆ %s v%s — %s</span>`,
					html.EscapeString(httpx.T(locale, "status.update_available")),
					html.EscapeString(st.Latest),
					html.EscapeString(httpx.T(locale, "settings.update.auto_blocked")))
				return
			}
			fmt.Fprint(w, updateUnavailableHTML(locale, st.Latest, autoUpdateGOOS))
		}
	})

	// Auto-update schedule settings (manager): enable + local time. Mirrors
	// POST /api/settings/eod's shape exactly (eod_api.go).
	// ut-docs#8493: "Skip this window" on the status-bar chip. One window
	// only, never the release: the next night installs as usual. Same gate
	// as the schedule form.
	mux.HandleFunc("POST /api/update/skip-window", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) {
			return
		}
		if !canPerform(d, r, "plugin_management") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		get := func(key string) string {
			v, _, _ := d.Settings.Get(r.Context(), key)
			return strings.TrimSpace(v)
		}
		enabled, hhmm := autoUpdateSchedule(get)
		if !enabled || get("sync.primary_url") != "" {
			http.Error(w, "automatic updates are off", http.StatusConflict)
			return
		}
		_, slotDate := autoUpdateNextWindow(time.Now(), hhmm, autoUpdateJitter(r.Context(), d), get(keyAutoUpdateLastAttempt))
		if slotDate == "" {
			http.Error(w, "no update time set", http.StatusConflict)
			return
		}
		if err := d.Settings.Set(r.Context(), keyAutoUpdateLastAttempt, slotDate); err != nil {
			http.Error(w, "could not skip", http.StatusInternalServerError)
			return
		}
		publishStagedChip(true, hhmm, autoUpdateJitter(r.Context(), d), slotDate, time.Now())
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/settings/update-schedule", func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		if !canPerform(d, r, "plugin_management") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		hhmm := strings.TrimSpace(r.Form.Get("time"))
		enabled := r.Form.Get("enabled") == "on" || r.Form.Get("enabled") == "1"
		// Enabled needs a time; a non-empty time must be HH:MM either way, so
		// the shop-wide stored value is never garbage (ut-docs#6551). Empty
		// while disabled is still allowed (the default applies if re-enabled).
		if (enabled || hhmm != "") && !eodTimeRe.MatchString(hhmm) {
			http.Error(w, "time must be HH:MM", http.StatusBadRequest)
			return
		}
		// "On" is stored as the default (unset), not "true" (ut-docs#2726
		// review): the setting replicates shop-wide, and an explicit "true"
		// would read as on for every replica too. "Off" is stored
		// explicitly and applies to the whole shop. Since ut-docs#2997 an
		// additional till sends the pair to its main till -- the value a
		// main till stores for itself, never the "true" it used to keep
		// locally until the next pull reverted it. A refusal writes nothing.
		val := ""
		if !enabled {
			val = "false"
		}
		kv := map[string]string{keyAutoUpdateEnabled: val, keyAutoUpdateTime: hhmm}
		// update.fleet_follow (ADR-0114 §5, ut-docs#2739): absent leaves the
		// key alone; next_idle is the default and stays unset; anything but
		// the two known values is refused before anything is written.
		if _, sent := r.Form["fleet_follow"]; sent {
			switch strings.TrimSpace(r.Form.Get("fleet_follow")) {
			case "", followPolicyNextIdle:
				kv[keyFleetFollow] = ""
			case followPolicyNightly:
				kv[keyFleetFollow] = followPolicyNightly
			default:
				http.Error(w, "fleet_follow must be next_idle or nightly", http.StatusBadRequest)
				return
			}
		}
		if err := saveShopSettings(r.Context(), d, elevationCheck{Outcome: allowed, ActorID: getSessionUserID(r)},
			kv); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "update_schedule_save", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// refuseInAppUpdate answers 404 and reports true on a channel that may not
// self-update (Google Play, App Store; ADR-0194 §2.3, ut-docs#6388). Called
// first by every update route, before any permission check or network call.
func refuseInAppUpdate(w http.ResponseWriter, r *http.Request) bool {
	if buildinfo.CurrentChannel().InAppUpdateAllowed() {
		return false
	}
	http.NotFound(w, r)
	return true
}
