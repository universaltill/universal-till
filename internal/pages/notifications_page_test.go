package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/notify/notifytest"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// ut-docs#6385 (ADR-0193): the notification centre's routes, bell, rows,
// dismiss/undo and the cashier/flag gates.

// countSpy counts Count calls: a viewer without notifications.view must never
// reach the count query (ADR-0176 §7).
type countSpy struct {
	notify.Notifier
	counts atomic.Int32
}

func (s *countSpy) Count(ctx context.Context, v notify.Viewer) (notify.Badge, error) {
	s.counts.Add(1)
	return s.Notifier.Count(ctx, v)
}

type centreRig struct {
	mux *http.ServeMux
	dp  *common.Deps
	svc *notify.Service
	spy *countSpy
}

func newNotifRig(t *testing.T, on bool) *centreRig {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatal(err)
	}
	httpx.InitI18n(i18n, "en")
	cfg := &config.Config{Theme: "default"}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	svc := notify.NewService(data.NewNotificationRepo(db), nil)
	spy := &countSpy{Notifier: svc}
	dp := &common.Deps{Cfg: cfg, Db: db, State: state, Menu: []common.MenuItem{},
		Settings: settings.NewStore(db), AuthSvc: auth.NewService(db), Notify: spy}
	mux := http.NewServeMux()
	registerNotificationsPages(mux, dp)
	notify.SetCenterOn(on)
	t.Cleanup(func() { notify.SetCenterOn(false) })
	return &centreRig{mux: mux, dp: dp, svc: svc, spy: spy}
}

func (r *centreRig) do(method, path string, u *auth.User, form url.Values) *httptest.ResponseRecorder {
	return centreDo(r.mux, method, path, u, form)
}

func (r *centreRig) raise(t *testing.T, it notify.Item) string {
	t.Helper()
	id, err := r.svc.Raise(context.Background(), it)
	if err != nil {
		t.Fatalf("raise %+v: %v", it, err)
	}
	return id
}

func updateItem(key string) notify.Item {
	return notify.Item{Kind: notify.KindUpdateAvailable, Key: key, Variant: "can_update", Params: map[string]string{"version": "v" + key}}
}

// testKind registers a kind that reuses the release-notes strings.
func testKind(t *testing.T, name string, mod func(*notify.Kind)) {
	t.Helper()
	k := notify.Kind{Name: name, Source: notify.SourceSystem, Severity: notify.SevInfo, MaxSeverity: notify.SevCritical,
		TitleKey: "notifications.kind.update_release_notes.title", BodyKey: "notifications.kind.update_release_notes.body",
		Targets: []string{"settings.about"}, Permission: notify.ViewPermission, Dismissible: true, CountsInBadge: true}
	if mod != nil {
		mod(&k)
	}
	notifytest.Register(t, k)
}

func TestNotifications_FlagOffIsInvisible(t *testing.T) {
	r := newNotifRig(t, false)
	for _, p := range []string{"/notifications", "/notifications/strip", "/notifications/toast"} {
		want := 404
		if p != "/notifications" {
			want = 200
		}
		if rec := r.do("GET", p, nMgr, nil); rec.Code != want {
			t.Errorf("%s with the centre off = %d, want %d", p, rec.Code, want)
		}
	}
	if rec := r.do("GET", "/notifications/bell", nMgr, nil); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "" {
		t.Errorf("bell with the centre off = %d %q, want an empty 200", rec.Code, rec.Body.String())
	}
	if rec := r.do("POST", "/notifications/read-all", nMgr, nil); rec.Code != 404 {
		t.Errorf("read-all with the centre off = %d, want 404", rec.Code)
	}
}

func TestNotifications_CashierGetsNothing(t *testing.T) {
	r := newNotifRig(t, true)
	r.raise(t, updateItem("9.9.9"))
	if rec := r.do("GET", "/notifications", nCash, nil); rec.Code != 403 {
		t.Errorf("cashier page = %d, want 403", rec.Code)
	}
	if rec := r.do("POST", "/notifications/read-all", nCash, nil); rec.Code != 403 {
		t.Errorf("cashier read-all = %d, want 403", rec.Code)
	}
	rec := r.do("GET", "/notifications/bell", nCash, nil)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "" {
		t.Errorf("cashier bell = %d %q, want an empty 200", rec.Code, rec.Body.String())
	}
	if n := r.spy.counts.Load(); n != 0 {
		t.Errorf("count query ran %d times for a cashier, want 0", n)
	}
}

func TestNotifications_BellStates(t *testing.T) {
	r := newNotifRig(t, true)
	body := r.do("GET", "/notifications/bell", nMgr, nil).Body.String()
	if !strings.Contains(body, `aria-label="Notifications"`) || strings.Contains(body, "notifications-badge") {
		t.Fatalf("zero unread must show the muted bell with label Notifications and no badge: %s", body)
	}
	id := r.raise(t, updateItem("0.36.2"))
	body = r.do("GET", "/notifications/bell", nMgr, nil).Body.String()
	if !strings.Contains(body, "Notifications, 1 unread") || !strings.Contains(body, `data-testid="notifications-badge"`) {
		t.Fatalf("one unread bell = %s", body)
	}
	rec := r.do("POST", "/notifications/"+id+"/read?go=1", nMgr, nil)
	if got := rec.Header().Get("HX-Redirect"); got != "/settings#settings-update" {
		t.Fatalf("read?go=1 HX-Redirect = %q, want /settings#settings-update", got)
	}
	body = r.do("GET", "/notifications/bell", nMgr, nil).Body.String()
	if strings.Contains(body, "notifications-badge") || !strings.Contains(body, "notifications-bell") {
		t.Fatalf("after reading, the bell stays without a badge: %s", body)
	}
	r.raise(t, updateItem("1.0.0"))
	// Local sources are capped at notify.MaxPerSource rows: fill one source.
	testKind(t, "test.many", func(k *notify.Kind) { k.Targets = nil })
	for i := 0; i < notify.MaxPerSource; i++ {
		r.raise(t, notify.Item{Kind: "test.many", Key: "k" + string(rune('a'+i)), Params: map[string]string{"version": "v1"}})
	}
	body = r.do("GET", "/notifications/bell", nMgr, nil).Body.String()
	if !strings.Contains(body, "9&#43;") || !strings.Contains(body, "Notifications, 11 unread") {
		t.Fatalf("11 unread: want 9+ shown and the real count in the label: %s", body)
	}
}

func TestNotifications_DotOnlyBell(t *testing.T) {
	r := newNotifRig(t, true)
	testKind(t, "test.dot", func(k *notify.Kind) { k.Dot = true; k.CountsInBadge = false })
	r.raise(t, notify.Item{Kind: "test.dot", Key: "d1", Params: map[string]string{"version": "v1"}})
	body := r.do("GET", "/notifications/bell", nMgr, nil).Body.String()
	if !strings.Contains(body, "notif-dot") || !strings.Contains(body, "Notifications, new suggestion") || strings.Contains(body, "notifications-badge") {
		t.Fatalf("dot-only bell = %s", body)
	}
}

func TestNotifications_BellTokenShortCircuits(t *testing.T) {
	r := newNotifRig(t, true)
	r.raise(t, updateItem("2.0.0"))
	body := r.do("GET", "/notifications/bell", nMgr, nil).Body.String()
	m := regexp.MustCompile(`data-g="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the bell must carry its generation token: %s", body)
	}
	before := r.spy.counts.Load()
	if rec := r.do("GET", "/notifications/bell?g="+url.QueryEscape(m[1]), nMgr, nil); rec.Code != 204 {
		t.Fatalf("unchanged token = %d, want 204", rec.Code)
	}
	if r.spy.counts.Load() != before {
		t.Fatal("an unchanged token must not run the count query")
	}
	notify.Touch()
	if rec := r.do("GET", "/notifications/bell?g="+url.QueryEscape(m[1]), nMgr, nil); rec.Code != 200 {
		t.Fatalf("after a generation bump = %d, want 200", rec.Code)
	}
}

func TestNotifications_OrderAndTabs(t *testing.T) {
	r := newNotifRig(t, true)
	testKind(t, "test.o", func(k *notify.Kind) { k.Pinnable = true })
	p := notify.Item{Kind: "test.o", Key: "pin", Pinned: true, Params: map[string]string{"version": "PIN"}}
	r.raise(t, p)
	r.raise(t, notify.Item{Kind: "test.o", Key: "crit", Severity: notify.SevCritical, Params: map[string]string{"version": "CRIT"}})
	for _, k := range []string{"a", "b", "c"} {
		r.raise(t, notify.Item{Kind: "test.o", Key: k, Params: map[string]string{"version": "INFO" + k}})
		time.Sleep(2 * time.Millisecond)
	}
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	idx := func(s string) int { return strings.Index(body, s) }
	if !(idx("PIN") >= 0 && idx("PIN") < idx("CRIT") && idx("CRIT") < idx("INFOc") && idx("INFOc") < idx("INFOb") && idx("INFOb") < idx("INFOa")) {
		t.Fatalf("order must be pinned, critical, then newest first: %s", body)
	}
	if !strings.Contains(body, "Pinned") || !strings.Contains(body, "Unread") {
		t.Fatalf("pinned and unread chips missing")
	}
	if strings.Contains(r.do("GET", "/notifications?tab=archive", nMgr, nil).Body.String(), "INFO") {
		t.Fatal("the archive lists only dismissed rows")
	}
}

func TestNotifications_DismissUndoAndArchive(t *testing.T) {
	r := newNotifRig(t, true)
	id := r.raise(t, updateItem("3.0.0"))
	rec := r.do("POST", "/notifications/"+id+"/dismiss", nMgr, nil)
	b := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(b, `role="status"`) || !strings.Contains(b, `data-undo-ms="8000"`) || !strings.Contains(b, "Notification dismissed.") {
		t.Fatalf("dismiss = %d %s", rec.Code, b)
	}
	if body := r.do("GET", "/notifications?tab=archive", nMgr, nil).Body.String(); !strings.Contains(body, id) {
		t.Fatal("a dismissed row lives in the Archive")
	}
	if body := r.do("GET", "/notifications", nMgr, nil).Body.String(); strings.Contains(body, id) {
		t.Fatal("a dismissed row leaves the Inbox")
	}
	rec = r.do("POST", "/notifications/"+id+"/undo", nMgr, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-notification-id="`+id+`"`) {
		t.Fatalf("undo = %d %s", rec.Code, rec.Body.String())
	}
	if body := r.do("GET", "/notifications", nMgr, nil).Body.String(); !strings.Contains(body, id) {
		t.Fatal("undo restores the row to the Inbox")
	}
}

// Review 2026-12-01: undo is a write like dismiss, so it is viewer-scoped too:
// an operator holding notifications.view but not settings must not undismiss
// (nor get the row fragment of) a settings-only row a manager just dismissed.
func TestNotifications_UndoIsViewerScoped(t *testing.T) {
	r := newNotifRig(t, true)
	for _, q := range []string{
		`INSERT INTO roles (role, label, origin) VALUES ('viewer6382','Viewer','cloud')`,
		`INSERT INTO role_permissions (role, action, granted) VALUES ('viewer6382','notifications.view',1)`,
	} {
		if _, err := r.dp.Db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	viewer := &auth.User{ID: "view-1", Role: "viewer6382"}
	id := r.raise(t, updateItem("3.1.0")) // required_permission = settings
	if rec := r.do("POST", "/notifications/"+id+"/dismiss", nMgr, nil); rec.Code != 200 {
		t.Fatalf("manager dismiss = %d", rec.Code)
	}
	rec := r.do("POST", "/notifications/"+id+"/undo", viewer, nil)
	if strings.Contains(rec.Body.String(), id) {
		t.Fatalf("viewer without settings got the row back from undo: %s", rec.Body.String())
	}
	rows, err := r.svc.List(context.Background(), mgrViewer, notify.Archive)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("the row must stay dismissed after a refused undo, archive = %+v err=%v", rows, err)
	}
}

func TestNotifications_CriticalAndPinnedAreNotDismissible(t *testing.T) {
	r := newNotifRig(t, true)
	testKind(t, "test.c", func(k *notify.Kind) { k.Pinnable = true })
	crit := r.raise(t, notify.Item{Kind: "test.c", Key: "c", Severity: notify.SevCritical, Params: map[string]string{"version": "C"}})
	pin := r.raise(t, notify.Item{Kind: "test.c", Key: "p", Pinned: true, Params: map[string]string{"version": "P"}})
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if strings.Count(body, "/dismiss") != 0 {
		t.Fatalf("no Dismiss on a critical or pinned row: %s", body)
	}
	if !strings.Contains(body, "Acknowledge") {
		t.Fatalf("a critical row shows Acknowledge to a manager: %s", body)
	}
	for _, id := range []string{crit, pin} {
		rec := r.do("POST", "/notifications/"+id+"/dismiss", nMgr, nil)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), `data-notification-id="`+id+`"`) {
			t.Fatalf("dismiss %s = %d, want 409 with the unchanged row", id, rec.Code)
		}
	}
	if rec := r.do("POST", "/notifications/"+crit+"/ack", nMgr, nil); rec.Code != 200 {
		t.Fatalf("ack = %d", rec.Code)
	}
	if rec := r.do("POST", "/notifications/"+crit+"/ack", nCash, nil); rec.Code != 403 {
		t.Fatalf("cashier ack = %d, want 403", rec.Code)
	}
}

func TestNotifications_ReadAllNeverDismissesNorTouchesPinned(t *testing.T) {
	r := newNotifRig(t, true)
	testKind(t, "test.r", func(k *notify.Kind) { k.Pinnable = true })
	pin := r.raise(t, notify.Item{Kind: "test.r", Key: "p", Pinned: true, Params: map[string]string{"version": "P"}})
	a := r.raise(t, notify.Item{Kind: "test.r", Key: "a", Params: map[string]string{"version": "A"}})
	rec := r.do("POST", "/notifications/read-all", nMgr, nil)
	if rec.Code != 200 {
		t.Fatalf("read-all = %d", rec.Code)
	}
	vw := notify.Viewer{Allowed: notify.Permissions()}
	rowA, _, _ := r.svc.Get(context.Background(), vw, a)
	rowP, _, _ := r.svc.Get(context.Background(), vw, pin)
	if rowA.ReadAt == nil || rowA.DismissedAt != nil {
		t.Fatalf("read-all must read but not dismiss: %+v", rowA)
	}
	if rowP.ReadAt != nil {
		t.Fatal("read-all must skip pinned rows")
	}
	if b := rec.Body.String(); strings.Contains(b, `data-testid="notifications-read-all"`) && !strings.Contains(b, pin) {
		t.Fatal("the pinned row must still be listed")
	}
}

func TestNotifications_NoTargetShowsNeutralTextAndMarkRead(t *testing.T) {
	r := newNotifRig(t, true)
	notify.SetAvailable("settings.about", func() bool { return false })
	t.Cleanup(func() { notify.SetAvailable("settings.about", nil) })
	testKind(t, "test.n", nil)
	r.raise(t, notify.Item{Kind: "test.n", Key: "n", Params: map[string]string{"version": "N"}})
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if !strings.Contains(body, "Not available on this till") || strings.Contains(body, "settings-about") {
		t.Fatalf("an unavailable target is plain text, no anchor: %s", body)
	}
	if !strings.Contains(body, "Mark read") {
		t.Fatalf("an unread row with no primary offers Mark read: %s", body)
	}
}

func TestNotifications_UpdateRowButtonNamesDestination(t *testing.T) {
	r := newNotifRig(t, true)
	r.raise(t, updateItem("0.36.3"))
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	for _, want := range []string{"Update available:", "v0.36.3", "Open Settings", `href="/settings#settings-update"`} {
		if !strings.Contains(body, want) {
			t.Errorf("update row missing %q in %s", want, body)
		}
	}
}

func TestNotifications_ViewerWithoutSettingNeverSeesUpdateRows(t *testing.T) {
	r := newNotifRig(t, true)
	r.raise(t, updateItem("0.36.4"))
	// Only notifications.view: the update row requires settings.
	b, _ := r.svc.Count(context.Background(), notify.Viewer{Allowed: []string{notify.ViewPermission}})
	if b.Unread != 0 {
		t.Fatalf("count without settings = %d, want 0", b.Unread)
	}
	if rows, _ := r.svc.List(context.Background(), notify.Viewer{Allowed: []string{notify.ViewPermission}}, notify.Inbox); len(rows) != 0 {
		t.Fatalf("list without settings = %d rows, want 0", len(rows))
	}
}

func TestNotifications_CloudRowRouteLinkPointsAtCentre(t *testing.T) {
	r := newNotifRig(t, true)
	now := time.Now().UTC()
	n := data.CloudNotice{ID: "cn1", Rev: 1, SenderKind: "platform", SenderName: "Universal Till", Severity: "info", Lang: "en-gb",
		Title: "Cloud hello", Body: "Hi there", LinkJSON: `{"kind":"route","target":"/notices","label":"See them"}`,
		StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(48 * time.Hour), CreatedAt: now.Add(-time.Hour)}
	if err := data.NewNotificationRepo(r.dp.Db).Mirror(context.Background(), []data.CloudNotice{n}, now); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if !strings.Contains(body, `href="/notifications"`) || strings.Contains(body, `href="/notices"`) || !strings.Contains(body, "See them") {
		t.Fatalf("a cloud /notices link renders as /notifications: %s", body)
	}
	if !strings.Contains(body, "Universal Till") || !strings.Contains(body, "Cloud hello") {
		t.Fatalf("cloud row missing: %s", body)
	}
}

func TestNotifications_StripAndToastOpenTheCentre(t *testing.T) {
	r := newNotifRig(t, true)
	now := time.Now().UTC()
	crit := data.CloudNotice{ID: "crit1", Rev: 1, SenderKind: "platform", SenderName: "UT", Severity: "critical", Lang: "en-gb",
		Title: "Be careful", Body: "b", StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(48 * time.Hour), CreatedAt: now.Add(-time.Hour)}
	imp := crit
	imp.ID, imp.Severity, imp.Title = "imp1", "important", "Heads up"
	if err := data.NewNotificationRepo(r.dp.Db).Mirror(context.Background(), []data.CloudNotice{crit, imp}, now); err != nil {
		t.Fatal(err)
	}
	strip := r.do("GET", "/notifications/strip", nMgr, nil).Body.String()
	if !strings.Contains(strip, `data-testid="notifications-strip"`) || !strings.Contains(strip, "open=crit1") || !strings.Contains(strip, "/notifications/crit1/ack?from=strip") {
		t.Fatalf("strip = %s", strip)
	}
	if cs := r.do("GET", "/notifications/strip", nCash, nil).Body.String(); !strings.Contains(cs, "A manager has been told") || strings.Contains(cs, "open=") {
		t.Fatalf("cashier strip is read-only: %s", cs)
	}
	toast := r.do("GET", "/notifications/toast", nMgr, nil).Body.String()
	if !strings.Contains(toast, `data-testid="notifications-toast"`) || !strings.Contains(toast, "Heads up") {
		t.Fatalf("toast = %s", toast)
	}
	if rec := r.do("GET", "/notifications/toast", nCash, nil); strings.TrimSpace(rec.Body.String()) != "" {
		t.Fatalf("cashier toast must be empty: %s", rec.Body.String())
	}
}

func TestNotifications_ShowMoreMarksRead(t *testing.T) {
	r := newNotifRig(t, true)
	now := time.Now().UTC()
	n := data.CloudNotice{ID: "long1", Rev: 1, SenderKind: "platform", SenderName: "UT", Severity: "info", Lang: "en-gb",
		Title: "Long one", Body: strings.Repeat("word ", 60), StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(48 * time.Hour), CreatedAt: now.Add(-time.Hour)}
	if err := data.NewNotificationRepo(r.dp.Db).Mirror(context.Background(), []data.CloudNotice{n}, now); err != nil {
		t.Fatal(err)
	}
	body := r.do("GET", "/notifications", nMgr, nil).Body.String()
	if !strings.Contains(body, "Show more") || !strings.Contains(body, "/notifications/long1/read?expand=1") {
		t.Fatalf("a long body offers Show more that marks read: %s", body)
	}
	rec := r.do("POST", "/notifications/long1/read?expand=1", nMgr, nil)
	if !strings.Contains(rec.Body.String(), "Show less") {
		t.Fatalf("expanded row = %s", rec.Body.String())
	}
	if row, _, _ := r.svc.Get(context.Background(), notify.Viewer{Allowed: notify.Permissions()}, "long1"); row.ReadAt == nil {
		t.Fatal("Show more marks the row read")
	}
}

func TestNotifications_MenuTileOnlyWhenCentreOnAndPermitted(t *testing.T) {
	r := newNotifRig(t, true)
	req := func(u *auth.User) *http.Request {
		return auth.WithUser(httptest.NewRequest("GET", "/menu", nil), *u)
	}
	visible := func(u *auth.User) bool {
		v := &menuVisibility{d: r.dp, r: req(u), memo: map[string]bool{}}
		return v.visible("notifications.view")
	}
	if !visible(nMgr) {
		t.Error("centre on: a manager sees the Notifications tile")
	}
	if visible(nCash) {
		t.Error("a cashier (no notifications.view) must not see the tile")
	}
	notify.SetCenterOn(false)
	if visible(nMgr) {
		t.Error("centre off: no tile for anyone")
	}
}
