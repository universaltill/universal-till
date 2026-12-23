package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/reportlib"
)

const libPluginDef = `{"definition":{"id":"staff_week","version":1,"title":"Staff this week","description":"","plans":"local_plus","shop_types":["all"],"catalogue_version":1,"spec":{"dataset":"sales_staff","measures":["net_sales_minor"],"group_by":["staff"],"window":{"preset":"this_week"},"sort":{"by":"net_sales_minor","desc":true},"limit":20,"chart":"bar"}}}`

func libraryAs(t *testing.T, mux *http.ServeMux, role, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), auth.User{ID: "u-" + role, Role: role})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// ADR-0280 §3.6: cashiers never reach the library or its routes.
func TestReportsLibrary_CashierForbidden(t *testing.T) {
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	for _, p := range []string{"/ui/reports/tab/library", "/ui/reports/library/run?id=builtin:sales_by_staff", "/ui/reports/library/staff-lines?staff=st-a"} {
		if rec := libraryAs(t, mux, "cashier", p); rec.Code != http.StatusForbidden {
			t.Errorf("cashier %s = %d, want 403", p, rec.Code)
		}
	}
}

// Each listed report says where it came from; a report plugin is run by
// its plugin-qualified key; the shop is pointed at the store for more and
// told when the cloud last brought its reports up to date.
func TestReportsLibrary_SourceChips(t *testing.T) {
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, q := range []string{
		`INSERT INTO staff (id, name, sort) VALUES ('st-a', 'Ali', 1)`,
		`INSERT INTO plugin_catalog(id,version,name,runtime,entrypoint,package_url,sha256,min_pos_version,api_version,published_at) VALUES('com.universaltill.report.staff','1.0.0','Staff pack','none','','https://x','00','0.0.0','1','2025-01-01')`,
		`INSERT INTO plugins(id,name,version,runtime,entrypoint,is_active) VALUES('com.universaltill.report.staff','Staff pack','1.0.0','none','',1)`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,label,config_json,is_active) VALUES('pe1','com.universaltill.report.staff','report','staff_week','Staff this week',?,1)`, libPluginDef); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{entitlement.KeyPlan: "local_plus", entitlement.KeySubscriptionStatus: "active",
		entitlement.KeyLastConfirmedAt: now.Format(time.RFC3339), reportlib.KeyFeedSyncedAt: now.Add(-time.Hour).Format(time.RFC3339)} {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	rec := libraryAs(t, mux, "admin", "/ui/reports/tab/library")
	body := rec.Body.String()
	for _, want := range []string{"Sales by staff · Built in", "Staff this week · Report store", "run?id=plugin:com.universaltill.report.staff:staff_week",
		`href="/plugins/store?type=report"`, "Get more reports", "Reports last updated"} {
		if !strings.Contains(body, want) {
			t.Errorf("tab missing %q\n%s", want, body)
		}
	}
	if rec := libraryAs(t, mux, "admin", "/ui/reports/library/run?id=plugin:com.universaltill.report.staff:staff_week"); rec.Code != http.StatusOK {
		t.Fatalf("run plugin report = %d\n%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(body, "only the sales rung up here") {
		t.Error("the main till shows no replica note")
	}
}

// ADR-0280 §3.7: an additional till holds only its own sales.
func TestReportsLibrary_ReplicaNote(t *testing.T) {
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	if err := dp.Settings.Set(t.Context(), "sync.primary_url", "https://main.local"); err != nil {
		t.Fatal(err)
	}
	body := libraryAs(t, mux, "admin", "/ui/reports/tab/library").Body.String()
	if !strings.Contains(body, "only the sales rung up here") {
		t.Fatalf("replica note missing\n%s", body)
	}
}
