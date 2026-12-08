package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cloudnotice"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// ut-docs#6384 (ADR-0193): the dark switch. Off = the till behaves as today;
// on = the legacy /notices slice steps aside. Cashiers can never flip it.

func newCentreRig(t *testing.T) (*http.ServeMux, *common.Deps) {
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
	dp := &common.Deps{Cfg: cfg, Db: db, State: state, Menu: []common.MenuItem{},
		Settings: settings.NewStore(db), AuthSvc: auth.NewService(db)}
	mux := http.NewServeMux()
	registerNoticesPages(mux, dp)
	registerNotificationsSettings(mux, dp)
	notify.SetCenterOn(false)
	t.Cleanup(func() { notify.SetCenterOn(false) })
	return mux, dp
}

func centreDo(mux *http.ServeMux, method, path string, u *auth.User, form url.Values) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if u != nil {
		req = auth.WithUser(req, *u)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestNotificationsToggle_CashierRefusedManagerFlips(t *testing.T) {
	mux, dp := newCentreRig(t)
	if rec := centreDo(mux, "POST", "/api/settings/notifications", nCash, url.Values{"enabled": {"on"}}); rec.Code != 403 {
		t.Fatalf("cashier toggle = %d, want 403", rec.Code)
	}
	if notify.CenterOn() {
		t.Fatal("a refused toggle must leave the centre off")
	}
	rec := centreDo(mux, "POST", "/api/settings/notifications", nMgr, url.Values{"enabled": {"on"}})
	if rec.Code != 204 || rec.Header().Get("HX-Trigger") != "notifications-changed" || !notify.CenterOn() {
		t.Fatalf("manager toggle = %d trigger %q on=%v, want 204 notifications-changed true", rec.Code, rec.Header().Get("HX-Trigger"), notify.CenterOn())
	}
	if v, _, _ := data.NewSettingsRepo(dp.Db).Get(context.Background(), "notifications.enabled"); v != "true" {
		t.Fatalf("stored notifications.enabled = %q, want true", v)
	}
	if rec := centreDo(mux, "POST", "/api/settings/notifications", nMgr, url.Values{"enabled": {"off"}}); rec.Code != 204 || notify.CenterOn() {
		t.Fatalf("turn off = %d on=%v, want 204 false", rec.Code, notify.CenterOn())
	}
}

func TestNotificationsBoot_LoadsFlagFromSettings(t *testing.T) {
	_, dp := newCentreRig(t)
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), data.NotificationsEnabledSettingsKey, "true"); err != nil {
		t.Fatal(err)
	}
	initNotifications(context.Background(), dp)
	if !notify.CenterOn() || dp.Notify == nil {
		t.Fatalf("boot load: on=%v notify=%v, want true and a service", notify.CenterOn(), dp.Notify)
	}
}

func TestNotices_LegacySliceIs404WhenTheCentreIsOn(t *testing.T) {
	mux, dp := newCentreRig(t)
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), cloudnotice.SettingEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if rec := centreDo(mux, "GET", "/notices", nMgr, nil); rec.Code != 200 {
		t.Fatalf("centre off, GET /notices = %d, want 200 (exactly as today)", rec.Code)
	}
	notify.SetCenterOn(true)
	if rec := centreDo(mux, "GET", "/notices", nMgr, nil); rec.Code != 404 {
		t.Fatalf("centre on, GET /notices = %d, want 404", rec.Code)
	}
	// the cloud-pull switch is unchanged
	if rec := centreDo(mux, "POST", "/api/settings/notices", nMgr, url.Values{"enabled": {"off"}}); rec.Code != 204 {
		t.Fatalf("POST /api/settings/notices with the centre on = %d, want 204", rec.Code)
	}
}
