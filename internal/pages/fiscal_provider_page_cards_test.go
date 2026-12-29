package pages

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
)

const providerPage = "/ui/settings/fiscal-provider"

func providerPageBody(t *testing.T, e *cnEnv) string {
	t.Helper()
	rec := e.do(t, "GET", providerPage, nil)
	if rec.Code != 200 {
		t.Fatalf("GET %s = %d", providerPage, rec.Code)
	}
	return rec.Body.String()
}

func setAll(t *testing.T, e *cnEnv, kv map[string]string) {
	t.Helper()
	if err := e.dp.Settings.SetMany(context.Background(), kv); err != nil {
		t.Fatal(err)
	}
}

// The page offers only the provider a shop can choose (ut-docs#8918, ADR-0293).
func TestFiscalProviderPage_OffersOnlyTheProviderThatCanBeChosen(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	body := providerPageBody(t, e)
	for _, gone := range []string{"fiskaly", `value="hardware_tse"`, en("settings.fiscal_provider.hardware.name")} {
		if strings.Contains(body, gone) {
			t.Errorf("the page still offers %q", gone)
		}
	}
	if !strings.Contains(body, "fiskaltrust") {
		t.Error("the page lost the one provider a shop can choose")
	}
}

// A till that stored one of the two old values starts, shows "None" as its
// provider and no dead option, and the stored value is not touched.
func TestFiscalProviderPage_OldStoredProviderReadsAsNone(t *testing.T) {
	if len(signingdevice.Drivers()) > 0 {
		t.Skip("this build has a signing card driver")
	}
	for _, old := range []string{fiscal.ProviderFiskalyManaged, fiscal.ProviderHardware} {
		t.Run(old, func(t *testing.T) {
			e := newCNEnv(t, okAnswer)
			setAll(t, e, map[string]string{fiscal.SigningProviderKey("DE"): old})
			body := providerPageBody(t, e)
			if !strings.Contains(body, "<h3>"+en("settings.fiscal_provider.none.name")+` <span class="chip tone-info">`+en("settings.fiscal_provider.current")) {
				t.Error("None is not shown as the current provider")
			}
			for _, gone := range []string{`id="signing-switch"`, `/ui/fiscal/device"`} {
				if strings.Contains(body, gone) {
					t.Errorf("dead option %q", gone)
				}
			}
			if !strings.Contains(body, `name="provider" value="none"`) || !strings.Contains(body, en("settings.fiscal_provider.none.old_choice")) {
				t.Error("the owner cannot clear the old choice")
			}
			if !strings.Contains(body, `name="provider" value="fiskaltrust"`) {
				t.Error("the shop cannot choose the working provider")
			}
			if v, _, _ := e.dp.Settings.Get(context.Background(), fiscal.SigningProviderKey("DE")); v != old {
				t.Errorf("reading the page changed the stored value to %q", v)
			}
		})
	}
}

// "Change to None here" is only said where the form is: an additional till cannot
// change the provider.
func TestFiscalProviderPage_OldChoiceNoteOnlyWithItsForm(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	setAll(t, e, map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderFiskalyManaged, "sync.primary_url": "http://primary.example"})
	body := providerPageBody(t, e)
	if strings.Contains(body, `name="provider" value="none"`) {
		t.Fatal("an additional till has the form")
	}
	if strings.Contains(body, en("settings.fiscal_provider.none.old_choice")) {
		t.Error("the page tells an additional till to change to None, without a form for it")
	}
}

// The old managed choice can be left for both choices of the page: sending the
// form works, not only showing it. (The signing card has its own rules.)
func TestFiscalProviderPage_OldManagedChoiceCanBeLeft(t *testing.T) {
	for _, to := range []string{fiscal.ProviderNone, fiscal.ProviderFiskaltrust} {
		t.Run(to, func(t *testing.T) {
			e := newCNEnv(t, okAnswer)
			setAll(t, e, map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderFiskalyManaged})
			rec := e.do(t, "POST", "/api/settings/fiscal-provider", url.Values{"provider": {to}, "owner_pin": {cnOwnerPIN}})
			if rec.Code != 303 || strings.Contains(rec.Header().Get("Location"), "blocked") {
				t.Fatalf("POST = %d to %q", rec.Code, rec.Header().Get("Location"))
			}
			if v, _, _ := e.dp.Settings.Get(context.Background(), fiscal.SigningProviderKey("DE")); v != to {
				t.Errorf("stored %q, want %q", v, to)
			}
			if strings.Contains(providerPageBody(t, e), en("settings.fiscal_provider.none.old_choice")) {
				t.Error("the old choice is gone, the note is not")
			}
		})
	}
}
