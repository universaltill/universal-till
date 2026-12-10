package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#574 (ADR-0147): the Report retention card enables cloud/both only
// with a cloud_backup entitlement, and on every till shows the pending
// upload count and a refused-upload warning; the status bar carries a chip
// for the refusal. Since ut-docs#4438 every till uploads, so an additional
// till shows its own state too.

func getSettingsBody(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/settings", nil), mgrUser)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// retentionSelect returns the retention card's <select name="mode"> markup.
func retentionSelect(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `hx-post="/api/settings/report-retention"`)
	if i < 0 {
		t.Fatal("retention form missing")
	}
	rest := body[i:]
	j := strings.Index(rest, "</select>")
	if j < 0 {
		t.Fatal("retention select missing")
	}
	return rest[:j]
}

func setKV(t *testing.T, d *common.Deps, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		if err := d.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func activeCloudBackup(t *testing.T, d *common.Deps) {
	t.Helper()
	setKV(t, d, map[string]string{
		entitlement.KeyPlan:               "shop",
		entitlement.KeySubscriptionStatus: "active",
		entitlement.KeyLastConfirmedAt:    time.Now().UTC().Format(time.RFC3339),
	})
}

func seedTwoArchives(t *testing.T, d *common.Deps) {
	t.Helper()
	repo := data.NewPOSRepo(d.Db)
	for _, p := range []string{"2026-09-01", "2026-09-02"} {
		if _, err := repo.ArchiveReport(t.Context(), "eod", p, []byte(`{}`), "", "", time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSettingsRetention_CloudOptionsNeedSubscription(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	sel := retentionSelect(t, getSettingsBody(t, mux))
	for _, v := range []string{`value="cloud" disabled`, `value="both" disabled`} {
		if !strings.Contains(sel, v) {
			t.Errorf("without a subscription the select must contain %q:\n%s", v, sel)
		}
	}
	if !strings.Contains(sel, "needs an active subscription") {
		t.Errorf("disabled options must say why:\n%s", sel)
	}
	if strings.Contains(sel, "coming soon") {
		t.Errorf("the old coming-soon hint is still rendered:\n%s", sel)
	}
}

func TestSettingsRetention_CloudOptionsEnabledWithCloudBackup(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	activeCloudBackup(t, d)
	sel := retentionSelect(t, getSettingsBody(t, mux))
	if strings.Contains(sel, "disabled") || strings.Contains(sel, "needs an active subscription") {
		t.Fatalf("with cloud_backup every mode must be selectable:\n%s", sel)
	}
}

// Every till uploads its own Z chain (ut-docs#4438), so the main till and
// an additional till both show their own pending count and refusal.
func TestSettingsRetention_EveryTillShowsPendingAndRefusal(t *testing.T) {
	cases := map[string]map[string]string{
		"main till": {},
		"replica":   {"sync.primary_url": "http://10.0.0.2:8080", "sync.till_id": "till-r1"},
	}
	for name, kv := range cases {
		t.Run(name, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			seedTwoArchives(t, d)
			setKV(t, d, map[string]string{
				common.KeyReportRetentionMode:       "cloud",
				data.ReportArchiveCloudRefusedAtKey: "2026-10-01T00:00:00Z",
			})
			setKV(t, d, kv)
			body := getSettingsBody(t, mux)
			if !strings.Contains(body, "Reports waiting to upload to the cloud: 2") {
				t.Errorf("pending upload count missing")
			}
			if !strings.Contains(body, "Cloud upload refused") {
				t.Errorf("refusal warning missing")
			}
		})
	}
}

func TestSettingsRetention_TillModeShowsNoCloudStatus(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	seedTwoArchives(t, d)
	setKV(t, d, map[string]string{common.KeyReportRetentionMode: "till", data.ReportArchiveCloudRefusedAtKey: "2026-10-01T00:00:00Z"})
	body := getSettingsBody(t, mux)
	if strings.Contains(body, "Reports waiting to upload") || strings.Contains(body, "Cloud upload refused") {
		t.Fatal("till mode must not show the cloud upload status")
	}
}

func getReportArchiveChip(t *testing.T, d *common.Deps, u auth.User) string {
	t.Helper()
	mux := http.NewServeMux()
	registerReportArchiveChip(mux, d)
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/report-archive-chip", nil), u)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /ui/report-archive-chip = %d", rec.Code)
	}
	return strings.TrimSpace(rec.Body.String())
}

func TestReportArchiveChip(t *testing.T) {
	refused := map[string]string{common.KeyReportRetentionMode: "cloud", data.ReportArchiveCloudRefusedAtKey: "2026-10-01T00:00:00Z"}

	t.Run("no refusal: empty", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "cloud"})
		if got := getReportArchiveChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty", got)
		}
	})
	t.Run("refused, cloud mode, main till: chip linking to the retention card", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, refused)
		got := getReportArchiveChip(t, d, mgrUser)
		if !strings.Contains(got, `data-testid="sb-report-archive"`) || !strings.Contains(got, "Report upload refused") {
			t.Fatalf("chip = %q", got)
		}
		if !strings.Contains(got, `href="/settings#settings-retention"`) {
			t.Fatalf("a manager's chip must link to the retention card: %q", got)
		}
	})
	t.Run("cashier: no chip (settings permission only, ut-docs#8072)", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, refused)
		if got := getReportArchiveChip(t, d, auth.User{ID: "c1", Role: "cashier"}); got != "" {
			t.Fatalf("cashier chip = %q, want empty", got)
		}
	})
	t.Run("till mode: empty", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, refused)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "till"})
		if got := getReportArchiveChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty in till mode", got)
		}
	})
	t.Run("replica: its own refusal shows its chip", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, refused)
		setKV(t, d, map[string]string{"sync.primary_url": "http://10.0.0.2:8080"})
		if got := getReportArchiveChip(t, d, mgrUser); !strings.Contains(got, `data-testid="sb-report-archive"`) {
			t.Fatalf("chip = %q, want the chip on a replica that uploads (ut-docs#4438)", got)
		}
	})
}

// The refusal state is per-till (never admin-synced): a replica must not
// inherit the main till's refusal, and the cloudsync writer and the page
// reader must agree on one key.
func TestReportArchiveRefusalKeyIsPerTill(t *testing.T) {
	if data.SettingScope(data.ReportArchiveCloudRefusedAtKey) != data.SettingPerTill {
		t.Fatalf("%s must be a per-till setting", data.ReportArchiveCloudRefusedAtKey)
	}
	if common.KeyReportRetentionMode != "store.report_retention_mode" {
		t.Fatalf("retention mode key moved: %q", common.KeyReportRetentionMode)
	}
}

// Tester finding B1 (ut-docs#574): the generic settings upsert must not be
// a side door around POST /api/settings/report-retention's validation,
// cloud_backup gate, elevation and audit (ADR-0147 §1) — even for an admin.
func TestSettingsUpsert_RefusesReportRetentionMode(t *testing.T) {
	mux, dp := newFiscalTestDeps(t)
	registerSettings(mux, dp)
	for _, v := range []string{"both", "cloud", "nonsense", "till"} {
		req := httptest.NewRequest(http.MethodPost, "/api/settings/upsert", strings.NewReader("key="+common.KeyReportRetentionMode+"&value="+v))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = auth.WithUser(req, auth.User{ID: "user1", Role: "admin"})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("upsert %s=%q: expected 403, got %d: %s", common.KeyReportRetentionMode, v, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Report retention card") {
			t.Fatalf("body = %q, want the translated pointer to the retention card", rec.Body.String())
		}
		if got, ok, _ := dp.Settings.Get(t.Context(), common.KeyReportRetentionMode); ok {
			t.Fatalf("upsert stored the mode %q", got)
		}
	}
}

// ---- ut-docs#8072: not-main and parked states of the status chip ----

func seedParked(t *testing.T, d *common.Deps) {
	t.Helper()
	seedTwoArchives(t, d)
	repo := data.NewPOSRepo(d.Db)
	rows, err := repo.ListUnackedReportArchives(t.Context(), "", 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("seed: %v %d", err, len(rows))
	}
	for _, r := range rows {
		if ok, err := repo.MarkReportArchiveParked(t.Context(), r.ID, "", time.Now()); err != nil || !ok {
			t.Fatalf("park: %v %v", ok, err)
		}
	}
}

func TestReportArchiveChip_NotMainParkedAndOrder(t *testing.T) {
	t.Run("not main", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "cloud", data.ReportArchiveNotMainAtKey: "2026-10-01T00:00:00Z"})
		got := getReportArchiveChip(t, d, mgrUser)
		if !strings.Contains(got, "Reports not uploaded: not the main till") || !strings.Contains(got, `data-state="not_main"`) {
			t.Fatalf("chip = %q", got)
		}
	})
	t.Run("parked count", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "cloud"})
		seedParked(t, d)
		got := getReportArchiveChip(t, d, mgrUser)
		if !strings.Contains(got, "2 reports kept on this till") || !strings.Contains(got, `data-state="parked"`) {
			t.Fatalf("chip = %q", got)
		}
	})
	t.Run("till mode empty, back to cloud shows count", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "till"})
		seedParked(t, d)
		if got := getReportArchiveChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty in till mode", got)
		}
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "both"})
		if got := getReportArchiveChip(t, d, mgrUser); !strings.Contains(got, "2 reports kept") {
			t.Fatalf("chip = %q", got)
		}
	})
	t.Run("order: not_main beats refused beats parked", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "cloud", data.ReportArchiveCloudRefusedAtKey: "2026-10-01T00:00:00Z"})
		seedParked(t, d)
		if got := getReportArchiveChip(t, d, mgrUser); !strings.Contains(got, `data-state="refused"`) {
			t.Fatalf("refused over parked: %q", got)
		}
		setKV(t, d, map[string]string{data.ReportArchiveNotMainAtKey: "2026-10-01T00:00:00Z"})
		if got := getReportArchiveChip(t, d, mgrUser); !strings.Contains(got, `data-state="not_main"`) {
			t.Fatalf("not_main over refused: %q", got)
		}
	})
	t.Run("joined till hides not_main", func(t *testing.T) {
		_, _, d := newFullAuthDeps(t)
		setKV(t, d, map[string]string{common.KeyReportRetentionMode: "cloud", data.ReportArchiveNotMainAtKey: "2026-10-01T00:00:00Z", "sync.primary_url": "http://10.0.0.2:8080"})
		if got := getReportArchiveChip(t, d, mgrUser); got != "" {
			t.Fatalf("chip = %q, want empty on a joined till", got)
		}
	})
}

func TestReportArchiveChip_NoDialogCashierHidden(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	setKV(t, d, map[string]string{common.KeyReportRetentionMode: "cloud", data.ReportArchiveNotMainAtKey: "2026-10-01T00:00:00Z"})
	if got := getReportArchiveChip(t, d, auth.User{ID: "c1", Role: "cashier"}); got != "" {
		t.Fatalf("cashier must get no chip: %q", got)
	}
	got := getReportArchiveChip(t, d, mgrUser)
	if !strings.Contains(got, "sb-item") || strings.Contains(got, "<dialog") || strings.Contains(got, "showModal") {
		t.Fatalf("chip = %q", got)
	}
	if strings.Contains(got, "Join this till") || !strings.Contains(got, "make this till the main till") {
		t.Fatalf("not-main hint must say make main, not join: %q", got)
	}
}

func TestReportArchiveNotMainKeyIsPerTill(t *testing.T) {
	if data.SettingScope(data.ReportArchiveNotMainAtKey) != data.SettingPerTill {
		t.Fatalf("%s must be a per-till setting", data.ReportArchiveNotMainAtKey)
	}
}
