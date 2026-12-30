package enroll

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#7657: the plugin-download fallback (EnsureRegistered) applies every
// honesty guard of the auto loop (ADR-0200 §5/§6), not only the stop switch.
func TestEnsureRegistered_AppliesEveryHonestyGuard_7657(t *testing.T) {
	cases := []struct {
		name     string
		version  string
		mutate   func(cfg *config.Config, kv *fakeKV, mainURL string)
		wantHits int32
	}{
		{"all guards pass", "0.37.0", func(*config.Config, *fakeKV, string) {}, 1},
		{"dev build", "dev", func(*config.Config, *fakeKV, string) {}, 0},
		{"demo", "0.37.0", func(c *config.Config, _ *fakeKV, _ string) { c.Demo = true }, 0},
		{"never register", "0.37.0", func(c *config.Config, _ *fakeKV, _ string) { c.NeverRegister = true }, 0},
		{"stopped", "0.37.0", func(_ *config.Config, kv *fakeKV, _ string) { _ = kv.Set(context.Background(), KeyStopped, "true") }, 0},
		{"setup incomplete", "0.37.0", func(_ *config.Config, kv *fakeKV, _ string) { _ = kv.Set(context.Background(), keySetupCompleted, "") }, 0},
		{"notice never shown", "0.37.0", func(_ *config.Config, kv *fakeKV, _ string) { _ = kv.Set(context.Background(), KeyNoticeShownAt, "") }, 0},
		{"old notice version", "0.37.0", func(_ *config.Config, kv *fakeKV, _ string) {
			_ = kv.Set(context.Background(), KeyNoticeVersion, "checkin-notice-v1")
		}, 0},
		{"any country, Iran included", "0.37.0", func(_ *config.Config, kv *fakeKV, _ string) {
			_ = kv.Set(context.Background(), StoreCountrySettingsKey, "IR")
		}, 1},
		// A paired replica (primary URL + sync bearer) would otherwise take the
		// registerOnReplica path to its main till; the main server counts that.
		{"replica", "0.37.0", func(_ *config.Config, kv *fakeKV, mainURL string) {
			_ = kv.Set(context.Background(), keySyncPrimaryURL, mainURL)
			_ = kv.Set(context.Background(), keySyncBearer, "b")
		}, 0},
		{"e2e seam on a source build", "dev", func(c *config.Config, _ *fakeKV, _ string) { c.E2EAutoRegister = true; c.NeverRegister = true }, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := newRegisterServer(t, nil)
			var mainHits atomic.Int32
			mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mainHits.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(mainSrv.Close)
			kv := readyKV(t)
			cfg := loopFixture(t, rs, kv)
			setReleaseVersion(t, tc.version)
			tc.mutate(cfg, kv, mainSrv.URL)
			EnsureRegistered(t.Context(), cfg, kv)
			if got := rs.hits.Load(); got != tc.wantHits {
				t.Fatalf("register hits = %d, want %d", got, tc.wantHits)
			}
			if tc.wantHits == 0 && mainHits.Load() != 0 {
				t.Fatalf("main till hit %d times, want 0", mainHits.Load())
			}
		})
	}
}

// allowLazyRegister gives kv the state the ADR-0200 honesty guards need for the
// plugin-download fallback to register: a release build, setup completed and a
// current notice. noticeVersion "" means NoticeVersion.
func allowLazyRegister(t *testing.T, kv Settings, noticeVersion string) {
	t.Helper()
	setReleaseVersion(t, "0.37.0")
	if noticeVersion == "" {
		noticeVersion = NoticeVersion
	}
	for k, v := range map[string]string{
		keySetupCompleted: "true",
		KeyNoticeShownAt:  time.Now().UTC().Format(time.RFC3339),
		KeyNoticeVersion:  noticeVersion,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
}
