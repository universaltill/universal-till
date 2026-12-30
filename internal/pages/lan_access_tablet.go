package pages

import (
	"context"
	"fmt"
	"html"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/lanaccess"
	"github.com/universaltill/universal-till/internal/lanandroid"
	"github.com/universaltill/universal-till/internal/lanip"
	"github.com/universaltill/universal-till/internal/lantls"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/procrestart"
)

// The Android tablet as a main till (ADR-0228, ut-docs#7327). The same
// lan.access key, but two states only (off, the default, and on), enforced by
// the bind (mobile.Start) and by the gate. See internal/lanandroid for the
// marker-file half of "on".
const (
	keyLANMigrated = "lan.access.migrated" // one-time migration ran (ADR-0228 Decision 5)
	keyLANNotice   = "lan.access.notice"   // one-time manager notice, until dismissed

	lanNoticeTurnedOff  = "turned_off"
	lanNoticeMigratedOn = "migrated_on"
)

// lanRestart restarts the embedded server in-process so a flip rebinds
// (procrestart, registered by mobile). A var only as a test seam: calling the
// real one in a unit test would re-exec the test binary.
var lanRestart = func() {
	if procrestart.Supported() {
		procrestart.Restart()
		return
	}
	logging.L().Warnf("lan access: this build cannot restart in-process; the new value applies after the till is reopened")
}

// lanSaleOpen reports a sale open on this device (the same test the
// unattended updater waits on). A var as a test seam.
var lanSaleOpen = func(d *common.Deps) bool {
	return d.Engine != nil && autoUpdateBusy(d)
}

// lanPolicyGen invalidates the cached Android policy after a flip.
var lanPolicyGen atomic.Uint64

// lanAndroidMode reads lan.access the Android way: only an explicit "on" is
// on; a stored "auto", a missing value and an unreadable value are "off".
func lanAndroidMode(ctx context.Context, d *common.Deps) string {
	if d.Settings == nil {
		return lanandroid.ModeOff
	}
	v, ok, err := d.Settings.Get(ctx, keyLANAccess)
	return lanandroid.Mode(v, ok, err)
}

// lanAndroidAllowed is the Android gate policy: marker AND database value
// both "on", and a LAN key to serve TLS with (no key, no LAN peers: the main
// never serves cleartext to the network). It never consults the pairing
// window or the tills list. Cached briefly (a port scan must not become a
// database load) and reset by a flip.
func lanAndroidAllowed(d *common.Deps) func() bool {
	var (
		mu   sync.Mutex
		at   time.Time
		last bool
		gen  uint64
		have bool
	)
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		if g := lanPolicyGen.Load(); have && g == gen && time.Since(at) < lanPolicyTTL {
			return last
		}
		gen = lanPolicyGen.Load()
		last = lantls.Serving() != nil &&
			lanandroid.Effective(paths.DataDir(), func() string { return lanAndroidMode(context.Background(), d) })
		have, at = true, time.Now()
		return last
	}
}

// lanAndroidStartup runs once the database is open, before any request is
// served. It runs the one-time migration (Decision 5) and then compares the
// marker with the database value: any disagreement resolves to OFF.
//
// The migration is once-only and fails closed. "Already migrated" is the
// database row OR the device-side record (lanandroid.MigratedDone), so a
// backup restored from an older build, which has no row, cannot replay it and
// open an OFF tablet. An unreadable row means "do nothing": a read error
// never decides ON.
func lanAndroidStartup(ctx context.Context, d *common.Deps, repo *data.TillsRepo) {
	if d.Settings == nil {
		return
	}
	dir := paths.DataDir()
	done, _, err := d.Settings.Get(ctx, keyLANMigrated)
	if err != nil {
		logging.L().Warnf("lan access: cannot read the migration record, leaving the LAN setting as it is: %v", err)
		return
	}
	if strings.TrimSpace(done) == "" {
		if !lanandroid.MigratedDone(dir) {
			lanAndroidMigrate(ctx, d, repo, dir)
			return
		}
		// Restored from a backup that predates the row: the migration already
		// ran on this device. Re-record it and fall through to the reconcile.
		_ = d.Settings.Set(ctx, keyLANMigrated, "1")
	}
	marker := lanandroid.MarkerOn(dir)
	mode := lanAndroidMode(ctx, d)
	if marker == (mode == lanandroid.ModeOn) {
		return // agree (both on, or both off)
	}
	logging.L().Warnf("lan access: marker (%v) and setting (%s) disagree: turning the LAN server off", marker, mode)
	lanAndroidApply(ctx, d, dir, false)
	_ = d.Settings.Set(ctx, keyLANNotice, lanNoticeTurnedOff)
	if lanandroid.BoundOpen() {
		lanRestart() // the listener is on every interface: rebind on loopback
	}
}

// lanMigrationWantsOn is the upgrade decision: ON only when this till is a
// main (it follows no other till) with at least one paired till. Any read
// error is OFF.
func lanMigrationWantsOn(ctx context.Context, d *common.Deps, repo *data.TillsRepo) bool {
	if repo == nil {
		return false
	}
	primary, _, err := d.Settings.Get(ctx, "sync.primary_url")
	if err != nil || strings.TrimSpace(primary) != "" {
		return false
	}
	tills, err := repo.ListTills(ctx)
	return err == nil && len(tills) > 0
}

// lanAndroidMigrate sets the new switch for a till that already runs the old
// always-open build. The device-side record is written FIRST: if it cannot be
// written the decision is OFF, so the migration can never run twice.
func lanAndroidMigrate(ctx context.Context, d *common.Deps, repo *data.TillsRepo, dir string) {
	on := lanMigrationWantsOn(ctx, d, repo)
	if err := lanandroid.SetMigrated(dir); err != nil {
		logging.L().Warnf("lan access: cannot record the migration on the device, deciding OFF: %v", err)
		on = false
	}
	if !lanAndroidApply(ctx, d, dir, on) {
		on = false
	}
	_ = d.Settings.Set(ctx, keyLANMigrated, "1")
	// Only a tablet that stays open for its tills says so. Nothing is said to a
	// new install, or to one that never accepted any till (no "no longer
	// accepts" notice where nothing was lost).
	notice := ""
	if on {
		notice = lanNoticeMigratedOn
	}
	_ = d.Settings.Set(ctx, keyLANNotice, notice)
	logging.L().Infof("lan access: migrated, other tills on this network = %v", on)
	if lanandroid.BoundOpen() != on {
		lanRestart()
	}
}

// lanAndroidApply writes both halves. Turning ON writes the database value
// first, turning OFF closes the marker first; either order leaves a crash
// between the two writes OFF, because ON needs both. Reports success.
func lanAndroidApply(ctx context.Context, d *common.Deps, dir string, on bool) bool {
	// Reset the cached policy before AND after the writes: an Accept between
	// the two would otherwise re-cache the old answer for the full TTL.
	lanPolicyGen.Add(1)
	defer lanPolicyGen.Add(1)
	if on {
		if err := d.Settings.Set(ctx, keyLANAccess, lanandroid.ModeOn); err != nil {
			logging.L().Warnf("lan access: save setting: %v", err)
			return false
		}
		if err := lanandroid.SetMarker(dir, true); err != nil {
			logging.L().Warnf("lan access: write marker: %v", err)
			_ = d.Settings.Set(ctx, keyLANAccess, lanandroid.ModeOff)
			return false
		}
		return true
	}
	if err := lanandroid.SetMarker(dir, false); err != nil {
		logging.L().Warnf("lan access: remove marker: %v", err)
	}
	if err := d.Settings.Set(ctx, keyLANAccess, lanandroid.ModeOff); err != nil {
		logging.L().Warnf("lan access: save setting: %v", err)
		return false
	}
	return true
}

// registerLANAccessTablet installs the Android policy and the Settings
// control. No desktop policy is installed: it opens on a pairing window and
// on "the shop has another till", neither of which may open an Android port.
func registerLANAccessTablet(mux *http.ServeMux, d *common.Deps, repo *data.TillsRepo) {
	if buildinfo.OnReaderApp() {
		registerLANAccessReader(mux, d)
		return
	}
	lanaccess.SetPolicy(nil)
	lanaccess.SetAndroidPolicy(lanAndroidAllowed(d))
	lanandroid.SetDBValue(func() string { return lanAndroidMode(context.Background(), d) })
	lanAndroidStartup(context.Background(), d, repo)

	// The Android main till's Add a till section includes this same switch
	// when it is off. Its confirm and save actions remain the Settings
	// fragment and endpoint below.
	mux.HandleFunc("GET /ui/tills/add-android-lan-access", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if lanAndroidMode(r.Context(), d) == lanandroid.ModeOn {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeLANAccessAndroidFragment(w, r, d, androidFragmentOpts{})
	})

	mux.HandleFunc("GET /ui/settings/lan-access", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			writeLANAccessAndroidFragment(w, r, d, androidFragmentOpts{ReadOnly: true})
			return
		}
		opts := androidFragmentOpts{}
		if c := r.URL.Query().Get("confirm"); c == "on" || c == "off" {
			opts.Confirm = c
		}
		writeLANAccessAndroidFragment(w, r, d, opts)
	})
	mux.HandleFunc("GET /ui/settings/lan-access/keep-awake", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		writeKeepAwakeCard(w, r, d, canPerform(d, r, "sync_management"), "")
	})
	mux.HandleFunc("POST /api/settings/lan-access/battery-settings", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		alert := ""
		if err := lanandroid.OpenBatterySettings(); err != nil {
			logging.L().Warnf("lan access: open battery settings: %v", err)
			alert = "settings.lan.android.keep_awake.open_failed"
		}
		writeKeepAwakeCard(w, r, d, true, alert)
	})
	mux.HandleFunc("POST /api/settings/lan-access/notice-dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = d.Settings.Set(r.Context(), keyLANNotice, "")
		writeLANAccessAndroidFragment(w, r, d, androidFragmentOpts{})
	})
	mux.HandleFunc("POST /api/settings/lan-access", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "sync_management") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		mode := r.Form.Get("mode")
		if mode != lanandroid.ModeOn && mode != lanandroid.ModeOff { // "auto" is not offered here
			http.Error(w, "bad mode", http.StatusBadRequest)
			return
		}
		if lanSaleOpen(d) {
			w.WriteHeader(http.StatusConflict)
			writeLANAccessAndroidFragment(w, r, d, androidFragmentOpts{Alert: "settings.lan.android.refused_sale"})
			return
		}
		on := mode == lanandroid.ModeOn
		if on == (lanAndroidMode(r.Context(), d) == lanandroid.ModeOn) && on == lanandroid.MarkerOn(paths.DataDir()) {
			writeLANAccessAndroidFragment(w, r, d, androidFragmentOpts{}) // already there
			return
		}
		if !lanAndroidApply(r.Context(), d, paths.DataDir(), on) {
			http.Error(w, "save failed", http.StatusInternalServerError)
			return
		}
		if !on {
			lanaccess.CloseWindow()
		}
		_ = d.Settings.Set(r.Context(), keyLANNotice, "")
		logging.L().Infof("settings: other tills on this network (Android) = %s", mode)
		writeLANAccessAndroidFragment(w, r, d, androidFragmentOpts{Applying: true})
		// The rebind needs a restart of the embedded server (not of the app);
		// it is scheduled after this response is on its way.
		lanRestart()
	})
}

// androidFragmentOpts picks what the Android control shows.
type androidFragmentOpts struct {
	ReadOnly bool   // no sync_management: state visible, no action
	Applying bool   // restart in flight
	Confirm  string // "on" or "off": show the in-page confirmation
	Alert    string // en.json key of a blocking message
}

// lanListenPort is the port the till serves on, for the address line.
func lanListenPort(d *common.Deps) string {
	if d.Cfg != nil {
		if _, p, err := net.SplitHostPort(d.Cfg.ListenAddr); err == nil {
			if n, err := strconv.Atoi(p); err == nil && n > 0 {
				return p
			}
		}
	}
	return "8080"
}

// writeLANAccessAndroidFragment renders the single two-state switch (ux.md
// section 1): same container testid family as the desktop control.
func writeLANAccessAndroidFragment(w http.ResponseWriter, r *http.Request, d *common.Deps, o androidFragmentOpts) {
	loc := httpx.ResolveLocale(w, r)
	t := func(k string) string { return html.EscapeString(httpx.T(loc, "settings.lan.android."+k)) }
	on := lanAndroidMode(r.Context(), d) == lanandroid.ModeOn
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	attrs := ""
	if o.Applying {
		// Poll until the restarted server answers; htmx keeps polling while it is down.
		attrs = ` hx-get="/ui/settings/lan-access" hx-trigger="every 3s" hx-swap="outerHTML" aria-busy="true"`
	}
	fmt.Fprintf(w, `<div class="set-gap-s" data-testid="lan-access-android"%s><h3>%s %s</h3>`,
		attrs, t("title"), httpx.HintHTML(httpx.T(loc, "settings.lan.android.help"), loc))

	if !o.ReadOnly {
		if n, _, _ := d.Settings.Get(r.Context(), keyLANNotice); n != "" {
			writeLANAndroidNotice(w, r, d, loc, n)
		}
	}
	if o.Alert != "" {
		fmt.Fprintf(w, `<p role="alert" data-testid="lan-access-android-alert">%s</p>`, html.EscapeString(httpx.T(loc, o.Alert)))
	}

	if o.Confirm != "" && !o.ReadOnly && !o.Applying {
		writeLANAndroidConfirm(w, r, d, loc, o.Confirm)
		fmt.Fprint(w, `</div>`)
		return
	}

	state := t("state_off")
	next := "on"
	if on {
		state, next = t("state_on"), "off"
	}
	sw := fmt.Sprintf(`<button type="button" role="switch" aria-checked="%t" class="btn btn-touch" style="min-height:56px;width:100%%;display:flex;justify-content:space-between" data-testid="lan-access-android-switch"`, on)
	switch {
	case o.ReadOnly:
		sw += ` aria-disabled="true"`
	case o.Applying:
		sw += ` disabled aria-busy="true"`
	default:
		sw += fmt.Sprintf(` hx-get="/ui/settings/lan-access?confirm=%s" hx-target="closest [data-testid=lan-access-android]" hx-swap="outerHTML"`, next)
	}
	fmt.Fprintf(w, `%s><span>%s</span><span>%s</span></button>`, sw, t("title"), state)

	switch {
	case o.Applying:
		fmt.Fprintf(w, `<p role="status" aria-busy="true">%s</p>`, t("restarting"))
	case o.ReadOnly:
		fmt.Fprintf(w, `<p class="muted">%s</p>`, t("manager_only"))
	}
	if !on {
		fmt.Fprintf(w, `<p role="status" data-testid="lan-access-android-status">%s</p>`, t("status_off"))
	} else if !o.Applying {
		writeLANAndroidOnStatus(w, d, loc)
		writeKeepAwakeCard(w, r, d, !o.ReadOnly, "")
	}
	fmt.Fprint(w, `</div>`)
}

// writeKeepAwakeCard renders the keep-awake guidance card (ADR-0228 Decision 4,
// ux.md section 2). It shows only while the LAN setting is ON. The single
// status comes from lanandroid.KeepAwakeState and only an exact "protected"
// from the shell reads as protected; anything unknown says "cannot check".
// The shell reports one overall state, so the four rows are instructions, not
// per-row verdicts. canAct=false (cashier) keeps the state but drops actions.
func writeKeepAwakeCard(w http.ResponseWriter, r *http.Request, d *common.Deps, canAct bool, alertKey string) {
	st := lanandroid.KeepAwakeState()
	if st.Status == lanandroid.ProtectionNotApplicable {
		return
	}
	loc := httpx.ResolveLocale(w, r)
	t := func(k string) string { return html.EscapeString(httpx.T(loc, "settings.lan.android.keep_awake."+k)) }
	fmt.Fprintf(w, `<div class="set-gap-s" data-testid="lan-access-android-keepawake"><h4>%s %s</h4>`, t("title"), httpx.HintHTML(httpx.T(loc, "settings.lan.android.keep_awake.intro"), loc))
	switch st.Status {
	case lanandroid.ProtectionProtected:
		fmt.Fprintf(w, `<p role="status" data-testid="keepawake-status-protected">%s</p>`, t("status_ok"))
	case lanandroid.ProtectionPartial:
		fmt.Fprintf(w, `<p role="alert" data-testid="keepawake-status-partial">%s</p>`,
			html.EscapeString(httpx.TM(loc, "settings.lan.android.keep_awake.status_partial_plural", map[string]any{"count": st.NeedsAction})))
	default:
		fmt.Fprintf(w, `<p role="alert" data-testid="keepawake-status-unknown">%s</p>`, t("status_unknown"))
	}
	if alertKey != "" {
		fmt.Fprintf(w, `<p role="alert" data-testid="keepawake-alert">%s</p>`, html.EscapeString(httpx.T(loc, alertKey)))
	}
	fmt.Fprintf(w, `<ul style="list-style:none;padding:0"><li style="min-height:48px">%s</li><li style="min-height:48px">%s <span class="muted">%s</span></li><li style="min-height:48px">%s</li><li style="min-height:48px">%s</li></ul>`,
		t("charger"), t("battery_opt"), t("battery_opt_help"), t("screen"), t("wifi"))
	if canAct {
		const target = ` hx-target="closest [data-testid=lan-access-android-keepawake]" hx-swap="outerHTML"`
		fmt.Fprintf(w, `<div style="display:flex;gap:12px;flex-wrap:wrap"><button type="button" class="btn btn-touch" style="min-height:48px" data-testid="keepawake-open-battery" hx-post="/api/settings/lan-access/battery-settings"%s>%s</button><button type="button" class="btn btn-touch secondary" style="min-height:48px" data-testid="keepawake-check-again" hx-get="/ui/settings/lan-access/keep-awake"%s>%s</button></div>`,
			target, t("open_battery"), target, t("check_again"))
	}
	fmt.Fprint(w, `</div>`)
}

func writeLANAndroidOnStatus(w http.ResponseWriter, d *common.Deps, loc string) {
	if lantls.Serving() == nil {
		fmt.Fprintf(w, `<p role="alert" data-testid="lan-access-android-status">%s</p>`,
			html.EscapeString(httpx.T(loc, "settings.lan.android.secure_unavailable")))
		return
	}
	ips := lanip.IPv4s()
	if len(ips) == 0 {
		fmt.Fprintf(w, `<p role="status" data-testid="lan-access-android-status">%s</p>`,
			html.EscapeString(httpx.T(loc, "settings.lan.android.no_address")))
		return
	}
	fmt.Fprintf(w, `<p role="status" data-testid="lan-access-android-status">%s</p><p class="muted" data-testid="lan-access-android-address">%s</p>`,
		html.EscapeString(httpx.T(loc, "settings.lan.android.status_on")),
		html.EscapeString(lanAddressLine(loc, ips[0].String(), lanListenPort(d))))
}

// lanAddressLine is "Reachable at ip:port". The pair travels as ONE string
// argument: a bare numeric {port} would be digit-grouped by the message
// formatter ("8,081"), which is wrong for an address someone types.
func lanAddressLine(loc, ip, port string) string {
	return httpx.TM(loc, "settings.lan.android.address", map[string]any{"hostport": net.JoinHostPort(ip, port)})
}

func writeLANAndroidNotice(w http.ResponseWriter, r *http.Request, d *common.Deps, loc, notice string) {
	var msg string
	switch notice {
	case lanNoticeMigratedOn:
		n := 0
		if tills, err := data.NewTillsRepo(d.Db).ListTills(r.Context()); err == nil {
			n = len(tills)
		}
		msg = httpx.TM(loc, "settings.lan.android.migrated_on_plural", map[string]any{"count": n})
	case lanNoticeTurnedOff:
		msg = httpx.T(loc, "settings.lan.android.turned_off")
	default:
		return
	}
	fmt.Fprintf(w, `<div role="status" data-testid="lan-access-android-notice"><p>%s</p><button type="button" class="btn btn-touch secondary" style="min-height:48px" data-testid="lan-access-android-notice-dismiss" hx-post="/api/settings/lan-access/notice-dismiss" hx-target="closest [data-testid=lan-access-android]" hx-swap="outerHTML">%s</button></div>`,
		html.EscapeString(msg), html.EscapeString(httpx.T(loc, "settings.lan.android.dismiss")))
}

// writeLANAndroidConfirm is the in-page confirmation (never window.confirm).
// Default focus is Cancel, the safe choice.
func writeLANAndroidConfirm(w http.ResponseWriter, r *http.Request, d *common.Deps, loc, dir string) {
	t := func(k string) string { return html.EscapeString(httpx.T(loc, "settings.lan.android."+k)) }
	fmt.Fprint(w, `<div role="dialog" aria-modal="true" aria-labelledby="lan-access-android-confirm-title" data-testid="lan-access-android-confirm">`)
	if dir == "on" {
		fmt.Fprintf(w, `<h4 id="lan-access-android-confirm-title">%s</h4><ul><li>%s</li><li>%s</li><li>%s</li></ul><p>%s</p>`,
			t("on_confirm_title"), t("on_confirm_1"), t("on_confirm_2"), t("on_confirm_3"), t("on_confirm_restart"))
	} else {
		n := 0
		if tills, err := data.NewTillsRepo(d.Db).ListTills(r.Context()); err == nil {
			n = len(tills)
		}
		fmt.Fprintf(w, `<h4 id="lan-access-android-confirm-title">%s</h4>`, t("off_confirm_title"))
		if n > 0 {
			fmt.Fprintf(w, `<p>%s</p>`, html.EscapeString(httpx.TM(loc, "settings.lan.android.off_confirm_body_plural", map[string]any{"count": n})))
		}
		fmt.Fprintf(w, `<p>%s</p>`, t("restart_notice"))
	}
	yes := t("on_confirm_yes")
	if dir == "off" {
		yes = t("off_confirm_yes")
	}
	fmt.Fprintf(w, `<div style="display:flex;gap:12px"><button type="button" class="btn btn-touch secondary" style="min-height:48px" autofocus data-testid="lan-access-android-cancel" hx-get="/ui/settings/lan-access" hx-target="closest [data-testid=lan-access-android]" hx-swap="outerHTML">%s</button><button type="button" class="btn btn-touch" style="min-height:48px" data-testid="lan-access-android-confirm-yes" hx-post="/api/settings/lan-access" hx-vals='{"mode":"%s"}' hx-target="closest [data-testid=lan-access-android]" hx-swap="outerHTML">%s</button></div></div>`,
		t("cancel"), dir, yes)
}

// refusePlainLANOnTablet answers 403 to a non-loopback caller that is not on
// TLS while the Android rules apply (ADR-0228 Decision 3, downgrade row).
// This device's own WebView is loopback and is never refused.
func refusePlainLANOnTablet(w http.ResponseWriter, r *http.Request) bool {
	if !lanandroid.Enabled() || r.TLS != nil {
		return false
	}
	if ip := net.ParseIP(sourceOf(r)); ip != nil && ip.IsLoopback() {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"data":null,"error":"secure link required"}` + "\n"))
	return true
}

// rejectRemoteLANAccessWrite refuses a cloud directive that would write the
// LAN access setting or its migration/notice rows (ADR-0228 Decision 1: the
// switch is chosen at the till itself, never remotely or through the
// connector). A remote "on" could not open the port anyway (no marker), but
// it must not be able to try.
func rejectRemoteLANAccessWrite(key string) error {
	if strings.HasPrefix(key, keyLANAccess) {
		return fmt.Errorf("%s is chosen at the till itself and cannot be set via a remote directive", key)
	}
	return nil
}

// registerLANAccessReader is the on-reader app's LAN answer (ADR-0235
// Decision 5): there is no LAN role. No policy opens the gate, the startup
// reconcile and the migration never run (a restored main-till backup must not
// write the marker or lan.access = on, restart, or call setLanMode(true)), a
// stale marker is removed, and the setting's routes answer 409 reader_build.
// The row is not rendered: nothing in the page loads the fragment.
func registerLANAccessReader(mux *http.ServeMux, d *common.Deps) {
	lanaccess.SetPolicy(nil)
	lanaccess.SetAndroidPolicy(nil)
	lanandroid.SetDBValue(func() string { return lanandroid.ModeOff })
	if lanandroid.MarkerOn(paths.DataDir()) {
		_ = lanandroid.SetMarker(paths.DataDir(), false)
	}
	refuse := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "reader_build", http.StatusConflict)
	}
	mux.HandleFunc("GET /ui/settings/lan-access", refuse)
	mux.HandleFunc("GET /ui/settings/lan-access/keep-awake", refuse)
	mux.HandleFunc("POST /api/settings/lan-access/battery-settings", refuse)
	mux.HandleFunc("POST /api/settings/lan-access/notice-dismiss", refuse)
	mux.HandleFunc("POST /api/settings/lan-access", refuse)

}
