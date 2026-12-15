package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7941 review: every Settings > Staff write is manager/admin only. A
// cashier gets 403 and nothing changes.
func TestStaffPage_CashierRefusedOnEveryPost(t *testing.T) {
	mux, _, dp := newFullAuthDeps(t)
	registerStaffPage(mux, dp)
	repo := data.NewStaffRepo(dp.Db)
	alex, err := repo.Create(t.Context(), "Alex")
	if err != nil {
		t.Fatal(err)
	}
	posts := []struct {
		path string
		form url.Values
	}{
		{"/settings/staff", url.Values{"name": {"Sam"}}},
		{"/settings/staff/" + alex.ID + "/rename", url.Values{"name": {"Alexa"}}},
		{"/settings/staff/" + alex.ID + "/active", url.Values{"active": {"false"}}},
		{"/settings/staff/ask", url.Values{"enabled": {"true"}}},
	}
	for _, p := range posts {
		if rec := postForm(mux, p.path, p.form, &cashierUser); rec.Code != http.StatusForbidden {
			t.Errorf("cashier POST %s = %d, want 403", p.path, rec.Code)
		}
	}
	if rec := getAs(mux, "/settings/staff", &cashierUser); rec.Code != http.StatusForbidden {
		t.Errorf("cashier GET /settings/staff = %d, want 403", rec.Code)
	}
	rows, err := repo.List(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "Alex" || !rows[0].Active {
		t.Fatalf("a refused cashier changed the roster: %+v", rows)
	}
	if got := mustSetting(t, dp, data.KeyAskStaff); got != "" {
		t.Fatalf("a refused cashier changed %s to %q", data.KeyAskStaff, got)
	}
}

// On the main till the switch is saved here and audited.
func TestStaffPage_AskSavedAndAuditedOnMain(t *testing.T) {
	mux, _, dp := newFullAuthDeps(t)
	registerStaffPage(mux, dp)

	rec := postForm(mux, "/settings/staff/ask", url.Values{"enabled": {"true"}}, &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings/staff" {
		t.Fatalf("POST ask = %d %q, want 303 to /settings/staff", rec.Code, rec.Header().Get("Location"))
	}
	if got := mustSetting(t, dp, data.KeyAskStaff); got != "true" {
		t.Fatalf("%s = %q, want true", data.KeyAskStaff, got)
	}
	if !hasAudit(t, dp, "settings", "staff", "staff_ask_changed") {
		t.Fatal("the switch change must be audited")
	}
}

// On an additional till the switch is the shop's: it goes to the main till in
// one call and is mirrored here.
func TestStaffPage_AskWritesThroughToMain(t *testing.T) {
	main := newSettingsSyncMain(t)
	mux, dp := newSettingsSyncReplica(t, main.srv.URL)
	registerStaffPage(mux, dp)

	rec := postForm(mux, "/settings/staff/ask", url.Values{"enabled": {"true"}}, &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings/staff" {
		t.Fatalf("replica POST ask = %d %q, want 303 to /settings/staff", rec.Code, rec.Header().Get("Location"))
	}
	if main.calls.Load() != 1 {
		t.Fatalf("main till calls = %d, want 1", main.calls.Load())
	}
	if got := mustSetting(t, main.dp, data.KeyAskStaff); got != "true" {
		t.Fatalf("main till %s = %q, want true", data.KeyAskStaff, got)
	}
	if got := mustSetting(t, dp, data.KeyAskStaff); got != "true" {
		t.Fatalf("replica %s = %q, want the mirrored true", data.KeyAskStaff, got)
	}
	if !hasAudit(t, dp, "settings", "staff", "staff_ask_changed") {
		t.Fatal("a successful change must be audited on this till")
	}
}

// With the main till away, an additional till refuses: nothing is written
// locally, nothing audited, and the page says why.
func TestStaffPage_AskRefusedWhenMainAway(t *testing.T) {
	mux, dp := newSettingsSyncReplica(t, deadPrimaryURL())
	registerStaffPage(mux, dp)

	rec := postForm(mux, "/settings/staff/ask", url.Values{"enabled": {"true"}}, &mgrUser)
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(loc, "err=settings.error.main_till_unreachable") {
		t.Fatalf("POST ask with main away = %d %q, want 303 with the unreachable error", rec.Code, loc)
	}
	if got := mustSetting(t, dp, data.KeyAskStaff); got != "" {
		t.Fatalf("a refused change wrote locally: %s = %q", data.KeyAskStaff, got)
	}
	if hasAudit(t, dp, "settings", "staff", "staff_ask_changed") {
		t.Fatal("a refused change must not be audited")
	}
}
