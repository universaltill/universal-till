package pages

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/releasenotes"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#6387 (ADR-0193): the update.available and update.release_notes
// producers. Raised on a state change only, local writes, centre on only.

var mgrViewer = notify.Viewer{Allowed: []string{notify.ViewPermission, "settings"}}

func (r *centreRig) rows(t *testing.T) []notify.Row {
	t.Helper()
	rows, err := r.svc.List(context.Background(), mgrViewer, notify.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// stubLatest pins httpx.UpdateLatest (what the last update check saw) for the
// test; setLatest changes it again within the same test.
func stubLatest(t *testing.T, v string) {
	t.Helper()
	orig := httpx.UpdateLatest
	t.Cleanup(func() { httpx.UpdateLatest = orig })
	setLatest(v)
}

func setLatest(v string) { httpx.UpdateLatest = func() string { return v } }

func TestUpdateRow_RaisedOnceAndSupersededByANewerVersion(t *testing.T) {
	r := newNotifRig(t, true)
	stubLatest(t, "0.36.3")
	ctx := context.Background()

	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateSelf, "0.36.3", "0.36.2")
	rows := r.rows(t)
	if len(rows) != 1 || rows[0].Kind != notify.KindUpdateAvailable || rows[0].Key != "0.36.3" || rows[0].Variant != "can_update" {
		t.Fatalf("rows after the first reconcile = %+v, want one update.available 0.36.3 can_update", rows)
	}
	if got, want := rows[0].Params["version"], "v"+httpx.UpdateLatest(); got != want {
		t.Fatalf("row version %q must equal the chip's latestversion %q", got, want)
	}
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if !strings.Contains(body, "Update available:") || !strings.Contains(body, "v0.36.3") {
		t.Fatalf("page must title the row 'Update available: v0.36.3': %s", body)
	}

	gen := notify.Generation()
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateSelf, "0.36.3", "0.36.2")
	if len(r.rows(t)) != 1 || notify.Generation() != gen {
		t.Fatalf("the same state again must leave one row and write nothing (generation %d -> %d)", gen, notify.Generation())
	}

	setLatest("0.36.4")
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateSelf, "0.36.4", "0.36.2")
	rows = r.rows(t)
	if len(rows) != 1 || rows[0].Key != "0.36.4" || !rows[0].Unread() {
		t.Fatalf("a newer version replaces the row with an unread one, got %+v", rows)
	}
}

func TestUpdateRow_ResolvedWhenNothingNewer(t *testing.T) {
	r := newNotifRig(t, true)
	stubLatest(t, "0.36.3")
	ctx := context.Background()
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateSelf, "0.36.3", "0.36.2")
	setLatest("0.36.3")
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateNone, "", "0.36.3")
	if n := len(r.rows(t)); n != 0 {
		t.Fatalf("running the latest version leaves %d update rows, want 0", n)
	}
}

func TestUpdateRow_OfflineKeepsNewerRowAndDropsStaleOne(t *testing.T) {
	r := newNotifRig(t, true)
	ctx := context.Background()
	stubLatest(t, "0.36.3")
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateSelf, "0.36.3", "0.36.2")
	setLatest("") // offline: latest unknown
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateNone, "", "0.36.2")
	if len(r.rows(t)) != 1 {
		t.Fatal("with latest unknown a row newer than the running build stays")
	}
	reconcileUpdateNotification(ctx, r.svc, httpx.UpdateNone, "", "0.36.3") // updated meanwhile
	if len(r.rows(t)) != 0 {
		t.Fatal("a row that is no longer newer than the running build is resolved")
	}
}

func TestUpdateRow_VariantEqualsStateAndBlockedTargetsHelp(t *testing.T) {
	cases := []struct {
		self, bridge, download, stuck bool
		want                          httpx.UpdateState
		href                          string
	}{
		{true, false, false, false, httpx.UpdateSelf, "/settings#settings-update"},
		{false, true, false, false, httpx.UpdateAndroid, "/settings#settings-update"},
		{false, false, true, false, httpx.UpdateDownload, "/settings#settings-update"},
		{false, false, false, true, httpx.UpdateBlocked, "/help/updates"},
		{false, false, false, false, httpx.UpdateUnavailable, "/settings#settings-update"},
	}
	for _, c := range cases {
		t.Run(string(c.want), func(t *testing.T) {
			r := newNotifRig(t, true)
			stubLatest(t, "0.37.0")
			oa, ob, oc, od, os := httpx.UpdateAvailable, httpx.UpdateInstallBridge, httpx.UpdateCanSelf, httpx.UpdateDownloadLink, httpx.UpdateAutoStuck
			httpx.UpdateAvailable = func() bool { return true }
			httpx.UpdateInstallBridge = func() bool { return c.bridge }
			httpx.UpdateCanSelf = func() bool { return c.self }
			httpx.UpdateDownloadLink = func() bool { return c.download }
			httpx.UpdateAutoStuck = func() bool { return c.stuck }
			t.Cleanup(func() {
				httpx.UpdateAvailable, httpx.UpdateInstallBridge, httpx.UpdateCanSelf, httpx.UpdateDownloadLink, httpx.UpdateAutoStuck = oa, ob, oc, od, os
			})
			st, latest := httpx.CurrentUpdateState()
			if st != c.want {
				t.Fatalf("state = %q, want %q", st, c.want)
			}
			reconcileUpdateNotification(context.Background(), r.svc, st, latest, "0.36.2")
			rows := r.rows(t)
			if len(rows) != 1 || rows[0].Variant != string(c.want) {
				t.Fatalf("row variant %+v, want %q (the chip's state)", rows, c.want)
			}
			rec := r.do("POST", "/notifications/"+rows[0].ID+"/read?go=1", nMgr, nil)
			if got := rec.Header().Get("HX-Redirect"); got != c.href {
				t.Fatalf("button destination = %q, want %q", got, c.href)
			}
		})
	}
}

// The row's button only navigates: nothing under /notifications installs.
func TestNotificationsPage_NeverStartsAnUpdate(t *testing.T) {
	chdirRoot(t)
	b, err := os.ReadFile("internal/pages/notifications_page.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"selfupdate", "/api/update"} {
		if strings.Contains(string(b), banned) {
			t.Errorf("notifications_page.go mentions %q: the centre must never start an update", banned)
		}
	}
}

func TestSetAutoUpdateStuck_ChangeRefreshesTheRow(t *testing.T) {
	r := newNotifRig(t, true)
	stubLatest(t, "0.37.1")
	oa, ob, oc, od, os := httpx.UpdateAvailable, httpx.UpdateInstallBridge, httpx.UpdateCanSelf, httpx.UpdateDownloadLink, httpx.UpdateAutoStuck
	httpx.UpdateAvailable = func() bool { return true }
	httpx.UpdateInstallBridge = func() bool { return false }
	httpx.UpdateCanSelf = func() bool { return false }
	httpx.UpdateDownloadLink = func() bool { return false }
	httpx.UpdateAutoStuck = updates.AutoUpdateStuck
	t.Cleanup(func() {
		updates.SetAutoUpdateStuck(false)
		setUpdateReconcile(nil)
		httpx.UpdateAvailable, httpx.UpdateInstallBridge, httpx.UpdateCanSelf, httpx.UpdateDownloadLink, httpx.UpdateAutoStuck = oa, ob, oc, od, os
	})
	updates.SetAutoUpdateStuck(false)
	setUpdateReconcile(func() {
		st, latest := httpx.CurrentUpdateState()
		reconcileUpdateNotification(context.Background(), r.svc, st, latest, "0.36.2")
	})
	setAutoUpdateStuck(false) // unchanged: no reconcile
	if len(r.rows(t)) != 0 {
		t.Fatal("an unchanged stuck decision must not raise anything")
	}
	setAutoUpdateStuck(true)
	if rows := r.rows(t); len(rows) != 1 || rows[0].Variant != "blocked" {
		t.Fatalf("becoming stuck must raise the blocked variant, got %+v", rows)
	}
}

func TestUpdateRow_CentreOffRaisesNothing(t *testing.T) {
	r := newNotifRig(t, false)
	stubLatest(t, "0.36.3")
	reconcileUpdateNotification(context.Background(), r.svc, httpx.UpdateSelf, "0.36.3", "0.36.2")
	reconcileReleaseNotesNotification(context.Background(), r.svc, "v0.36.2")
	notify.SetCenterOn(true)
	if n := len(r.rows(t)); n != 0 {
		t.Fatalf("flag off: %d rows raised, want 0", n)
	}
}

func TestReleaseNotesRow_RaisedOnceExpiresInThirtyDaysAndReadMarksSeen(t *testing.T) {
	r := newNotifRig(t, true)
	old := buildinfo.Version
	buildinfo.Version = "0.36.2"
	t.Cleanup(func() { buildinfo.Version = old })
	tag := releasenotes.Tag("0.36.2")
	ctx := context.Background()
	reconcileReleaseNotesNotification(ctx, r.svc, tag)
	reconcileReleaseNotesNotification(ctx, r.svc, tag) // a restart: same key, no duplicate
	rows := r.rows(t)
	if len(rows) != 1 || rows[0].Kind != notify.KindUpdateReleaseNotes || rows[0].Key != tag {
		t.Fatalf("rows = %+v, want one update.release_notes %s", rows, tag)
	}
	if d := time.Until(rows[0].ExpiresAt); d < 29*24*time.Hour || d > 30*24*time.Hour+time.Minute {
		t.Fatalf("expires in %v, want about 30 days", d)
	}
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if !strings.Contains(body, "Updated to") || !strings.Contains(body, "Open Settings") {
		t.Fatalf("release-notes row not rendered: %s", body)
	}
	rec := r.do("POST", "/notifications/"+rows[0].ID+"/read?go=1", nMgr, nil)
	if got := rec.Header().Get("HX-Redirect"); got != "/settings#settings-about" {
		t.Fatalf("destination = %q, want /settings#settings-about", got)
	}
	if got := getSetting3091(t, r.dp.Settings, data.ReleaseNotesSeenVersionSettingsKey); got != tag {
		t.Fatalf("seen_version = %q, want %q (so the chip stays gone if the centre is switched off)", got, tag)
	}
	reconcileReleaseNotesNotification(ctx, r.svc, tag)
	if rows = r.rows(t); len(rows) != 1 || rows[0].ReadAt == nil {
		t.Fatalf("a restart keeps the read mark, got %+v", rows)
	}
}

func TestReleaseNotesRow_NoTagRaisesNothing(t *testing.T) {
	r := newNotifRig(t, true)
	reconcileReleaseNotesNotification(context.Background(), r.svc, "")
	if len(r.rows(t)) != 0 {
		t.Fatal("no pending notes: no row")
	}
}

// Page renders never write: 10 renders, 0 Raise calls.
type raiseSpy struct {
	notify.Notifier
	raises atomic.Int32
}

func (s *raiseSpy) Raise(ctx context.Context, it notify.Item) (string, error) {
	s.raises.Add(1)
	return s.Notifier.Raise(ctx, it)
}

func TestNotificationRenders_NeverRaise(t *testing.T) {
	r := newNotifRig(t, true)
	spy := &raiseSpy{Notifier: r.spy}
	r.dp.Notify = spy
	for i := 0; i < 10; i++ {
		r.do("GET", "/notifications", nMgr, nil)
		r.do("GET", "/notifications/bell", nMgr, nil)
	}
	if n := spy.raises.Load(); n != 0 {
		t.Fatalf("%d Raise calls from 20 renders, want 0", n)
	}
}

func TestUpdateRows_CashierSeesNothing(t *testing.T) {
	r := newNotifRig(t, true)
	reconcileUpdateNotification(context.Background(), r.svc, httpx.UpdateSelf, "0.36.3", "0.36.2")
	stubLatest(t, "0.36.3")
	if rec := r.do("GET", "/notifications", nCash, nil); rec.Code != 403 {
		t.Fatalf("cashier page = %d, want 403", rec.Code)
	}
	if body := r.do("GET", "/notifications/bell", nCash, nil).Body.String(); strings.TrimSpace(body) != "" {
		t.Fatalf("cashier bell must be empty: %s", body)
	}
}

// ut-docs#7578: the sb-plugin-update chip becomes the update.plugins row.

var pluginMgrViewer = notify.Viewer{Allowed: []string{notify.ViewPermission, "settings", "plugin_management"}}

func (r *centreRig) pluginRows(t *testing.T, v notify.Viewer) []notify.Row {
	t.Helper()
	rows, err := r.svc.List(context.Background(), v, notify.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	var out []notify.Row
	for _, row := range rows {
		if row.Kind == notify.KindUpdatePlugins {
			out = append(out, row)
		}
	}
	return out
}

func TestPluginUpdateRow_RaisedOnceResolvedAtZero(t *testing.T) {
	r := newNotifRig(t, true)
	ctx := context.Background()
	st := plugins.PendingUpdateStatus{Count: 3, Key: "paaaa"}
	reconcilePluginUpdateNotification(ctx, r.svc, st)
	rows := r.pluginRows(t, pluginMgrViewer)
	if len(rows) != 1 || rows[0].Variant != "install" || rows[0].Target != "plugins.updates" || rows[0].Params["count"] != "3" {
		t.Fatalf("rows = %+v, want one install row, count 3, target plugins.updates", rows)
	}
	if err := r.svc.MarkRead(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		reconcilePluginUpdateNotification(ctx, r.svc, st)
	}
	rows = r.pluginRows(t, pluginMgrViewer)
	if len(rows) != 1 || rows[0].ReadAt == nil {
		t.Fatalf("10 identical reconciles must keep one read row, got %+v", rows)
	}
	reconcilePluginUpdateNotification(ctx, r.svc, plugins.PendingUpdateStatus{})
	if rows := r.pluginRows(t, pluginMgrViewer); len(rows) != 0 {
		t.Fatalf("count 0 must resolve the row, got %+v", rows)
	}
}

func TestPluginUpdateRow_NewSetSupersedes(t *testing.T) {
	r := newNotifRig(t, true)
	ctx := context.Background()
	reconcilePluginUpdateNotification(ctx, r.svc, plugins.PendingUpdateStatus{Count: 1, Key: "pkeya"})
	rows := r.pluginRows(t, pluginMgrViewer)
	if err := r.svc.MarkRead(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	reconcilePluginUpdateNotification(ctx, r.svc, plugins.PendingUpdateStatus{Count: 2, Key: "pkeyb"})
	rows = r.pluginRows(t, pluginMgrViewer)
	if len(rows) != 1 || rows[0].Key != "pkeyb" || !rows[0].Unread() {
		t.Fatalf("a new set must leave one unread row with the new key, got %+v", rows)
	}
}

func TestPluginUpdateRow_JoinedTillTargetsSettingsNotMainTill(t *testing.T) {
	r := newNotifRig(t, true)
	reconcilePluginUpdateNotification(context.Background(), r.svc,
		plugins.PendingUpdateStatus{Count: 2, Key: "pjoin", MainTillURL: "http://192.168.1.136:8080"})
	rows := r.pluginRows(t, pluginMgrViewer)
	if len(rows) != 1 || rows[0].Variant != "from_main" || rows[0].Target != "settings.tills_others" {
		t.Fatalf("rows = %+v, want from_main -> settings.tills_others", rows)
	}
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if !strings.Contains(body, `href="/settings#settings-tills-others"`) {
		t.Fatalf("page must link Open Settings: %s", body)
	}
	if strings.Contains(body, "192.168.1.136") {
		t.Fatal("the main till's address must never reach the row")
	}
	if !strings.Contains(body, "Install plugin updates there.") {
		t.Fatalf("missing joined-till body: %s", body)
	}
}

func TestPluginUpdateRow_CentreOffRaisesNothing(t *testing.T) {
	r := newNotifRig(t, false)
	reconcilePluginUpdateNotification(context.Background(), r.svc, plugins.PendingUpdateStatus{Count: 3, Key: "poff"})
	notify.SetCenterOn(true)
	if rows := r.pluginRows(t, pluginMgrViewer); len(rows) != 0 {
		t.Fatalf("centre off must raise nothing, got %+v", rows)
	}
}

func TestPluginUpdateRow_CashierSeesNothing(t *testing.T) {
	r := newNotifRig(t, true)
	reconcilePluginUpdateNotification(context.Background(), r.svc, plugins.PendingUpdateStatus{Count: 3, Key: "pcash"})
	if rows := r.pluginRows(t, notify.Viewer{Allowed: []string{notify.ViewPermission}}); len(rows) != 0 {
		t.Fatalf("a viewer without plugin_management must see no row, got %+v", rows)
	}
}

func TestReconcileAll_UnknownPendingStateKeepsRow(t *testing.T) {
	r := newNotifRig(t, true)
	ctx := context.Background()
	reconcilePluginUpdateNotification(ctx, r.svc, plugins.PendingUpdateStatus{Count: 3, Key: "pkeep"})
	plugins.ResetPendingUpdatesForTest()
	t.Cleanup(plugins.ResetPendingUpdatesForTest)
	reconcileAllNotifications(ctx, r.dp)
	if rows := r.pluginRows(t, pluginMgrViewer); len(rows) != 1 {
		t.Fatalf("unknown pending state must keep the row, got %+v", rows)
	}
}
