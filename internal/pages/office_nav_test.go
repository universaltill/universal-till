package pages

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

func officeDeps(t *testing.T, mode string) *common.Deps {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	seedForPages(t, db)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatal(err)
	}
	httpx.InitI18n(i18n, "en")
	cfg := &config.Config{Theme: "default"}
	dp := &common.Deps{Cfg: cfg, Db: db, State: common.LoadState(t.Context(), settings.NewStore(db), cfg),
		Menu: []common.MenuItem{{Href: "/reports", Label: "nav.reports"}, {Href: "/journal", Label: "nav.journal"}}, Settings: settings.NewStore(db)}
	httpx.InitDisplayMode(mode)
	httpx.InitOfficeNav(func(r *http.Request) *httpx.OfficeNav { return officeNav(dp, r) })
	t.Cleanup(func() { httpx.InitDisplayMode(""); httpx.InitOfficeNav(nil) })
	return dp
}

func TestOfficeNav_TreeMarksThePageAndItsParent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := officeDeps(t, "backoffice")
	for path, want := range map[string]string{
		"/reports": "/reports", "/customers/42": "/customers", "/settings/staff": "/settings/staff",
	} {
		nav := officeNav(dp, httptest.NewRequest(http.MethodGet, path, nil))
		if nav == nil || nav.Selling {
			t.Fatalf("%s: want the tree, got %+v", path, nav)
		}
		var got []string
		for _, g := range nav.Groups {
			for _, it := range g.Items {
				if it.Current {
					got = append(got, it.Href)
					if !g.Open {
						t.Errorf("%s: branch %s is closed over the current page", path, g.Key)
					}
				}
			}
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s: current rows %v, want %s", path, got, want)
		}
	}
}

func TestOfficeNav_OnlyInBackOfficeAndNotOnTheSaleScreen(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := officeDeps(t, "register")
	req := httptest.NewRequest(http.MethodGet, "/reports", nil)
	if nav := officeNav(dp, req); nav != nil {
		t.Fatalf("register mode got the tree: %+v", nav)
	}
	httpx.InitDisplayMode("backoffice")
	if nav := officeNav(dp, httptest.NewRequest(http.MethodGet, "/?stay=1", nil)); nav == nil || !nav.Selling {
		t.Fatalf("sale screen: want the normal rail with a way back, got %+v", nav)
	}
}

// A cashier on a back office till may not open the back office: normal rail.
func TestOfficeNav_CashierKeepsTheRail(t *testing.T) {
	t.Setenv("UT_AUTH", "")
	dp := officeDeps(t, "backoffice")
	if nav := officeNav(dp, httptest.NewRequest(http.MethodGet, "/journal", nil)); nav != nil {
		t.Fatalf("nobody signed in, still got the tree: %+v", nav)
	}
}

// One tap must never change what the till is for (owner, 30 Dec 2026).
func TestOfficePage_RendersTreeAndEveryModeButtonAsksFirst(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := officeDeps(t, "backoffice")
	mux := http.NewServeMux()
	registerBackofficePage(mux, dp)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backoffice", nil))
	body := rec.Body.String()
	for _, want := range []string{`id="office-tree"`, `href="/catalog"`, `data-testid="mode-switch"`, ` office"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	if strings.Contains(body, `data-testid="nav-till"`) {
		t.Error("the icon rail is drawn beside the tree")
	}
	forms := strings.Count(body, `hx-post="/api/settings/display-mode"`)
	if asks := strings.Count(body, `mode-switch-msg" `) + strings.Count(body, `hx-swap="none" hx-confirm=`); forms != 3 || asks < 3 {
		t.Errorf("%d mode forms, %d of them ask first", forms, asks)
	}
}
