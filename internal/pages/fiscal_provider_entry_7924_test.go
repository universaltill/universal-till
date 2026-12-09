package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/uislot"
)

// ut-docs#7924: the Settings entry for the fiscal / TSE provider page shows
// only when the page can work. One predicate serves the menu and the page.
func TestFiscalProviderEntryVisible_Matrix(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T) *common.Deps
		want  bool
	}{
		{"flag on, DE, signer answers", func(t *testing.T) *common.Deps {
			return newCNEnv(t, okAnswer).dp
		}, true},
		{"flag off", func(t *testing.T) *common.Deps {
			dp := newCNEnv(t, okAnswer).dp
			dp.Cfg.DETSEProviderChoice = false
			return dp
		}, false},
		{"not a choosing market", func(t *testing.T) *common.Deps {
			dp := newCNEnv(t, okAnswer).dp
			dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
			return dp
		}, false},
		{"no driver and no signer", func(t *testing.T) *common.Deps {
			return newCNEnv(t, nil).dp
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dp := c.setup(t)
			if got := fiscalProviderEntryVisible(t.Context(), dp); got != c.want {
				t.Fatalf("fiscalProviderEntryVisible = %v, want %v", got, c.want)
			}
		})
	}
}

func TestFiscalProviderEntry_IsInCoreMenuAdminGroupAndGatedBySettings(t *testing.T) {
	var found bool
	for _, e := range uislot.CoreMenu {
		if e.Key == "/ui/settings/fiscal-provider" {
			found = true
			if e.Group != "menu.group.administration" || e.VisibleIf != "fiscal_provider_de" || e.LabelKey != "settings.fiscal_provider.title" {
				t.Fatalf("unexpected entry: %+v", e)
			}
		}
	}
	if !found {
		t.Fatal("CoreMenu has no /ui/settings/fiscal-provider entry")
	}
	if menuCompositePredicates["fiscal_provider_de"] != "settings" {
		t.Fatalf("fiscal_provider_de must map to the settings permission, got %q", menuCompositePredicates["fiscal_provider_de"])
	}
}

func TestFiscalProviderPage_FlagOffShowsCalmNotAvailableMessage(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	e.dp.Cfg.DETSEProviderChoice = false
	rec := e.do(t, http.MethodGet, "/ui/settings/fiscal-provider", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	want := httpx.T("en", "settings.fiscal_provider.unavailable_on_till")
	if want == "settings.fiscal_provider.unavailable_on_till" || !strings.Contains(want, "not available on this till") {
		t.Fatalf("locale key missing or wrong: %q", want)
	}
	body := rec.Body.String()
	if !strings.Contains(body, want) {
		t.Fatalf("body lacks the not-available message %q: %s", want, body)
	}
	if strings.Contains(body, "<h1>"+httpx.T("en", "error.page.title")+"</h1>") {
		t.Fatalf("body must not show the generic failure heading: %s", body)
	}
	rec = e.do(t, http.MethodGet, "/ui/settings/fiscal-provider/connect", nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("connect page: status %d, body lacks message: %s", rec.Code, rec.Body.String())
	}
}
