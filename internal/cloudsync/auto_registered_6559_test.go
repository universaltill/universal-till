package cloudsync

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
)

// ADR-0238 d1/d4 (supersedes the ADR-0200 s1 rule this test pinned): every
// till sends its shop name and till name, auto-registered or claimed, paid or
// not, but only after checkin-notice-v3 was shown; under v2 no report type
// carries them (legal #7716 H1/H3).
func TestAutoRegisteredUnpaidTillSendsNoNames(t *testing.T) {
	cases := []struct {
		name      string
		autoReg   bool
		allowed   bool // paid (sync allowed)
		notice    string
		wantNames bool
	}{
		{"auto-registered and unpaid, v2", true, false, enroll.NoticeVersionV2, false},
		{"auto-registered but paid, v2", true, true, enroll.NoticeVersionV2, false},
		{"claimed or paired (not marked) and unpaid, v2", false, false, enroll.NoticeVersionV2, false},
		{"auto-registered and unpaid, v3", true, false, enroll.NoticeVersion, true},
		{"auto-registered but paid, v3", true, true, enroll.NoticeVersion, true},
		{"claimed or paired (not marked) and unpaid, v3", false, false, enroll.NoticeVersion, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			settings := data.NewSettingsRepo(db)
			ctx := context.Background()
			if err := settings.Set(ctx, "till.name", "Front Counter"); err != nil {
				t.Fatal(err)
			}
			seedSettings(t, settings, noticeAt(tc.notice))
			if tc.autoReg {
				if err := settings.Set(ctx, enroll.KeyAutoRegistered, "true"); err != nil {
					t.Fatal(err)
				}
			}
			prev := syncAllowedFn
			syncAllowedFn = func(context.Context, entitlement.Reader) bool { return tc.allowed }
			t.Cleanup(func() { syncAllowedFn = prev })
			hooks := Hooks{DeviceExtra: func(context.Context) map[string]any {
				return map[string]any{"store_name": "Corner Shop", "country": "GB"}
			}}
			dev := buildSyncRequest(ctx, testCfg(""), settings, hooks).devices[0]
			_, hasName := dev["name"]
			_, hasStore := dev["store_name"]
			if hasName != tc.wantNames || hasStore != tc.wantNames {
				t.Fatalf("name present=%v store_name present=%v, want both %v", hasName, hasStore, tc.wantNames)
			}
			if dev["country"] != "GB" {
				t.Errorf("a non-name field was dropped: %v", dev)
			}
		})
	}
}

// The start-up check-in of an auto-registered till obeys the same guards as
// register (dev build, demo, never-register, notice); a till that was
// not auto-registered keeps today's behaviour.
func TestStartupCheckinOfAutoRegisteredTillHonoursTheRegisterGuards(t *testing.T) {
	cases := []struct {
		name    string
		autoReg bool
		mutate  func(db *data.SettingsRepo)
		version string
		cfgFn   func(c *config.Config)
		want    bool // makes a request
	}{
		{"all guards pass", true, func(*data.SettingsRepo) {}, "0.30.20", nil, true},
		{"notice not shown", true, func(s *data.SettingsRepo) { _ = s.Set(context.Background(), enroll.KeyNoticeShownAt, "") }, "0.30.20", nil, false},
		{"any country, Iran included", true, func(s *data.SettingsRepo) { _ = s.Set(context.Background(), enroll.StoreCountrySettingsKey, "IR") }, "0.30.20", nil, true},
		{"dev build", true, func(*data.SettingsRepo) {}, "dev", nil, false},
		{"never register", true, func(*data.SettingsRepo) {}, "0.30.20", func(c *config.Config) { c.NeverRegister = true }, false},
		{"demo", true, func(*data.SettingsRepo) {}, "0.30.20", func(c *config.Config) { c.Demo = true }, false},
		{"not auto-registered keeps existing behaviour (no notice needed)", false, func(s *data.SettingsRepo) { _ = s.Set(context.Background(), enroll.KeyNoticeShownAt, "") }, "0.30.20", nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cloud, srv, db, _ := startupFixture(t, http.StatusPaymentRequired)
			pinVersion(t, tc.version)
			settings := data.NewSettingsRepo(db)
			if err := settings.SetMany(context.Background(), map[string]string{
				"setup.completed":       "true",
				enroll.KeyNoticeShownAt: time.Now().UTC().Format(time.RFC3339),
				enroll.KeyNoticeVersion: enroll.NoticeVersion,
			}); err != nil {
				t.Fatal(err)
			}
			if tc.autoReg {
				_ = settings.Set(context.Background(), enroll.KeyAutoRegistered, "true")
			}
			tc.mutate(settings)
			cfg := testCfg(srv.URL)
			if tc.cfgFn != nil {
				tc.cfgFn(cfg)
			}
			armStartup()
			_, _ = tick(context.Background(), cfg, db, Hooks{}) // the cloud answers 402: an error by design
			if got := len(cloud.requests()) > 0; got != tc.want {
				t.Fatalf("made a request = %v, want %v (requests %v)", got, tc.want, cloud.requests())
			}
		})
	}
}
