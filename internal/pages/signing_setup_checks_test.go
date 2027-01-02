package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fiscalconnect"
)

// What the signing setup checks before and while a connection changes.

// Every POST of these pages takes a form of this till's own pages only.
func TestSigningSetup_OnlyOwnPagesMayPost(t *testing.T) {
	e := newECEnv(t)
	form := saSave("sandbox", cnOwnerPIN)
	form.Set("provider", fiscal.ProviderFiskaltrust)
	form.Set("cashbox_id", cnAccountID)
	form.Set("state", "off")
	form.Set("details_checked", "yes")
	routes := 0
	for route := range demoDeniedRoutes {
		path, ok := strings.CutPrefix(route, "POST ")
		if !ok || !strings.HasPrefix(path, saAPI) {
			continue
		}
		routes++
		for name, head := range map[string][2]string{"origin": {"Origin", "http://example.com:9999"}, "site": {"Sec-Fetch-Site", "same-site"}} {
			req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set(head[0], head[1])
			if rec := e.send(req); rec.Code != http.StatusForbidden {
				t.Errorf("%s, %s: %d", path, name, rec.Code)
			}
		}
	}
	if routes != 9 {
		t.Errorf("%d routes checked, want 9", routes)
	}
	e.untouched(t)
	if e.get(t, fiscalSigningSwitchKey) != "" {
		t.Error("signing was switched off")
	}
	// The till's own page.
	req := httptest.NewRequest("POST", ecSelect, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", "http://example.com")
	e.send(req)
	if _, ok := cnStored(t); !ok {
		t.Error("the till's own page is refused")
	}
}

// A change made while a tap waits for the cloud stays.
func TestEasyConnect_ChangeWhileATapWaits(t *testing.T) {
	typed := saSave("sandbox", "")
	typed.Set("access_token", "typed-by-hand")
	for name, c := range map[string]struct {
		path string
		form url.Values
	}{
		"removed": {connectAPI + "/remove", url.Values{"owner_pin": {cnOwnerPIN}}},
		"None":    {saAPI, url.Values{"provider": {"none"}, "owner_pin": {cnOwnerPIN}}},
		"typed":   {connectAPI + "/save", typed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newECEnv(t)
			e.tap(t, cnAccountID)
			e.cloud.beforeReply = func() { e.wantPost(t, c.path, c.form, http.StatusSeeOther) }
			rec := e.tap(t, pfOtherAccount)
			if !strings.Contains(seen(e.after(t, rec)), en(ecKeys+"error.superseded")) {
				t.Errorf("the page does not say why: %s", rec.Header().Get("Location"))
			}
			acc, stored := cnStored(t)
			provider := e.get(t, fiscal.SigningProviderKey("DE"))
			switch name {
			case "removed":
				if stored {
					t.Error("connected again")
				}
			case "None":
				if provider != fiscal.ProviderNone || acc.AccountID != cnAccountID {
					t.Errorf("provider %q, account %s", provider, acc.AccountID)
				}
			case "typed":
				if acc.AccessToken != "typed-by-hand" {
					t.Error("the typed connection is gone")
				}
			}
		})
	}
}

// An account that was just stored never shows the passed test of the one before.
func TestEasyConnect_NewAccountCountsAsUntestedFromTheStart(t *testing.T) {
	e := newECEnv(t)
	e.tap(t, cnAccountID)
	ran := false
	e.onStatus = func(ctx context.Context) {
		ran, e.onStatus = true, nil
		if acc, _ := cnStored(t); acc.AccountID != pfOtherAccount || easyTested(ctx, e.dp) {
			t.Errorf("%s counts as tested", acc.AccountID)
		}
	}
	e.tap(t, pfOtherAccount)
	if !ran || !easyTested(t.Context(), e.dp) {
		t.Error("not tested afterwards")
	}
}

// If that cannot be noted, nothing is stored: by tap and by hand.
func TestEasyConnect_StopsWhenTheOldResultCannotBeMarked(t *testing.T) {
	for _, way := range []string{"tap", "typed"} {
		t.Run(way, func(t *testing.T) {
			e := newECEnv(t)
			e.tap(t, cnAccountID)
			before, _ := cnStored(t)
			for _, op := range []string{"INSERT", "UPDATE"} {
				if _, err := e.dp.Db.Exec(`CREATE TRIGGER no_status_` + op + ` BEFORE ` + op + ` ON settings WHEN NEW.key = '` + fiscal.SigningProviderStatusKey("DE") + `' BEGIN SELECT RAISE(ABORT, 'full'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if way == "tap" {
				e.tap(t, pfOtherAccount)
			} else {
				form := saSave("sandbox", "")
				form.Set("account_id", pfOtherAccount)
				e.wantPost(t, connectAPI+"/save", form, http.StatusInternalServerError)
			}
			if acc, _ := cnStored(t); acc != before {
				t.Errorf("stored %s", acc.AccountID)
			}
		})
	}
}

// withCard: a card signs in this shop, or did (ADR-0293).
func withCard(t *testing.T) *ecEnv {
	t.Helper()
	e := newECEnv(t)
	e.set(t, fiscal.SigningProviderKey("DE"), fiscal.ProviderHardware)
	e.set(t, keySDSerial, "serial-1")
	return e
}

func TestSigningSetup_LeavingASetUpCardAsksForThePIN(t *testing.T) {
	e := withCard(t)
	if !strings.Contains(formOf(t, e.page(t, saPage), saAPI), saPINField) {
		t.Error("no PIN field")
	}
	choose := strings.LastIndex(e.page(t, saPage), `value="`+fiscal.ProviderFiskaltrust+`"`)
	if choose < 0 || !strings.Contains(e.page(t, saPage)[choose:], saPINField) {
		t.Error("Choose has no PIN field")
	}
	e.wantPost(t, saAPI, saChoose(""), http.StatusForbidden)
	if rec := e.tap(t, cnAccountID); rec.Header().Get("Location") != saPage {
		t.Errorf("a tap leads to %q, want the page with the PIN", rec.Header().Get("Location"))
	}
	_, err := e.directive(t, ecPayload(cnAccountID))
	ecRefused(t, err, "change_at_till", ecKeys+"error.change_at_till")
	if got := e.get(t, fiscal.SigningProviderKey("DE")); got != fiscal.ProviderHardware {
		t.Errorf("provider %q", got)
	}
	if _, n := e.cloud.counts(); n != 0 {
		t.Error("the cloud was asked")
	}
}

// "Signing card" was stored without a card: nothing to protect.
func TestSigningSetup_LeavingACardThatWasNeverSetUpIsFree(t *testing.T) {
	old := signingDrivers
	signingDrivers = func() []string { return nil }
	t.Cleanup(func() { signingDrivers = old })
	e := newECEnv(t)
	e.set(t, fiscal.SigningProviderKey("DE"), fiscal.ProviderHardware)
	e.wantPost(t, saAPI, saChoose(""), http.StatusSeeOther)
	if got := e.get(t, fiscal.SigningProviderKey("DE")); got != fiscal.ProviderFiskaltrust {
		t.Errorf("provider %q", got)
	}
}

// signingNeedsPIN is the one rule for the page, the choice, a tap and my.
func TestSigningNeedsPIN(t *testing.T) {
	e := newECEnv(t)
	check := func(what, from string, want bool) {
		t.Helper()
		if got := signingNeedsPIN(t.Context(), e.dp, from); got != want {
			t.Errorf("%s: %v", what, got)
		}
	}
	check("nothing chosen", fiscal.ProviderNone, false)
	e.tap(t, cnAccountID)
	check("test connection", fiscal.ProviderFiskaltrust, false)
	if err := fiscal.NewCloudAccountCredentialStore().Save(fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: cnAccountID, AccessToken: "x", Environment: "production"}); err != nil {
		t.Fatal(err)
	}
	check("live connection", fiscal.ProviderFiskaltrust, true)
}

func TestEasyConnect_NoAnswerInTimeHasItsOwnWords(t *testing.T) {
	r := refuseCloud(&fiscalconnect.Error{Code: fiscalconnect.CodeTimeout})
	if r.code != "provider_unavailable" || r.keys[0] != ecKeys+"error.timeout" || en(r.keys[0]) == r.keys[0] {
		t.Errorf("%+v", r)
	}
	if r := refuseCloud(&fiscalconnect.Error{Code: fiscalconnect.CodeOffline}); r.code != "provider_unavailable" || r.keys[0] != ecKeys+"error.offline" {
		t.Errorf("%+v", r)
	}
	if r := refuseCloud(errors.New("x")); r.code != "invalid_request" {
		t.Errorf("%+v", r)
	}
}
