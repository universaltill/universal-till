package pages

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7306 fix round after the Fable review (F1-F6, F8).

var fixMgr = &auth.User{ID: "mgr1", Role: "manager"}

func postPayout(mux *http.ServeMux, cashierID string) *httptest.ResponseRecorder {
	form := url.Values{"date": {time.Now().Format("2006-01-02")}, "cashier_id": {cashierID}, "source_type": {"tip"}, "amount": {"700"}}
	return postForm(mux, "/api/reports/worker-allocations", form, fixMgr)
}

func allocRows(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM worker_allocations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// F2: the payout request refuses a retired payee id (removed, or join-kept),
// with a translated 409 and no new row; a live payee is still accepted.
func TestF2_PayoutRefusesRetiredPayee(t *testing.T) {
	mux, ar, exec, db := newPayeeManageEnv(t)
	removed, _, _ := ar.EnsurePayee(t.Context(), "Sam Jones")
	exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, removed)
	if rec := postPayeeAction(mux, removed, "remove", url.Values{}, adminUser, nil); rec.Code != http.StatusOK {
		t.Fatalf("remove: %d", rec.Code)
	}
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim lee~kept1','Kim Lee','payee',0)`)
	live, _, _ := ar.EnsurePayee(t.Context(), "Ann Lee")
	for _, id := range []string{removed, "kept1"} {
		rec := postPayout(mux, id)
		if rec.Code != http.StatusConflict {
			t.Fatalf("retired id %s: %d %s, want 409", id, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "This worker was removed") {
			t.Fatalf("want the translated sentence, got %q", rec.Body.String())
		}
	}
	if n := allocRows(t, db); n != 1 {
		t.Fatalf("allocation rows = %d, want the 1 seeded (no new row)", n)
	}
	if rec := postPayout(mux, live); rec.Code != http.StatusOK {
		t.Fatalf("a live payee must still be accepted: %d %s", rec.Code, rec.Body.String())
	}
}

// F1 (handler): a till that follows a main till may Remove, never Correct, a
// retired local row, and refuses Remove on a row the bundle carries. The card
// lists only retired rows there.
func TestF1_FollowerRemovesRetiredRowOnlyAndCardListsOnlyThose(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := dp.Db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('adm7306','adm7306','Admin Seven','admin',1)`)
	ar := data.NewAuthRepo(dp.Db)
	carried, _, _ := ar.EnsurePayee(t.Context(), "Ann Lee")
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('gone1','payee:sam jones~gone1','Sam Jones','payee',0)`)
	exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','','gone1',500,'2026-01-05T10:00:00Z','')`)
	exec(`INSERT INTO payee_kept_local(user_id) VALUES('gone1')`) // set by the bundle apply
	// N1: a retired row the bundle carries (no mark) is the main till's.
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('carr1','payee:kim~carr1','Kim','payee',0)`)
	if err := dp.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	tab := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	if !strings.Contains(tab, `data-id="gone1"`) {
		t.Error("a follower must show the card for a retired local row")
	}
	if strings.Contains(tab, `data-id="`+carried+`"`) {
		t.Error("a follower must not list a row the main till carries")
	}
	if strings.Contains(tab, "data-payee-correct data-confirm-q") {
		t.Error("a follower never offers Correct")
	}
	// /name on a follower: 409, even for a retired row and a carried row.
	for _, id := range []string{"gone1", carried} {
		if rec := postPayeeAction(mux, id, "name", url.Values{"name": {"Zed"}}, adminUser, nil); rec.Code != http.StatusConflict {
			t.Errorf("/name on a follower for %s: %d, want 409", id, rec.Code)
		}
	}
	if strings.Contains(tab, `data-id="carr1"`) {
		t.Error("a follower must not list a retired row the bundle carries")
	}
	if rec := postPayeeAction(mux, "carr1", "remove", url.Values{}, adminUser, nil); rec.Code != http.StatusConflict {
		t.Errorf("remove of a retired bundle-carried row on a follower: %d, want 409", rec.Code)
	}
	if rec := postPayeeAction(mux, carried, "remove", url.Values{}, adminUser, nil); rec.Code != http.StatusConflict {
		t.Errorf("remove of a bundle row on a follower: %d, want 409", rec.Code)
	}
	rec := postPayeeAction(mux, "gone1", "remove", url.Values{}, adminUser, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":false`) {
		t.Fatalf("follower remove of a retired row: %d %s", rec.Code, rec.Body.String())
	}
	u, _, _ := ar.GetUser(t.Context(), "gone1")
	if u.DisplayName != "Former worker gone1" || strings.Contains(strings.ToLower(u.Username), "sam") {
		t.Fatalf("not anonymised: %+v", u)
	}
	if rec := postPayeeAction(mux, "gone1", "remove", url.Values{}, adminUser, nil); rec.Code != http.StatusConflict {
		t.Errorf("remove twice: %d, want 409", rec.Code)
	}
}

// M7: the yuzde tab's payout form leaves a retired payee out.
func TestM7_YuzdeTabLeavesRetiredPayeeOut(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "TR")
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim lee~kept1','Kim Lee Retired','payee',0),('live1','payee:ann lee','Ann Lee Live','payee',0)`); err != nil {
		t.Fatal(err)
	}
	body := getWithUser(mux, "/ui/reports/tab/yuzde-usulu", fixMgr).Body.String()
	i := strings.Index(body, `<select name="cashier_id"`)
	if i < 0 {
		t.Fatal("no worker select")
	}
	sel := body[i : i+strings.Index(body[i:], "</select>")]
	if !strings.Contains(sel, "Ann Lee Live") || strings.Contains(sel, "Kim Lee Retired") {
		t.Fatalf("yuzde worker list: %s", sel)
	}
}

// F3: the dialog carries no country figure other than the UK three years; the
// key is marked for the legal review.
func TestF3_ConfirmDialogHasNoCountryFigures(t *testing.T) {
	b, err := readEnLocale()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.Contains(line, `"reports.tips.payee_remove_confirm`) {
			continue
		}
		for _, bad := range []string{"Germany", "Turkey", "most others", "10", "record is deleted"} {
			if strings.Contains(line, bad) {
				t.Errorf("%q must not appear in: %s", bad, line)
			}
		}
	}
	meta, err := os.ReadFile("web/i18n-meta/en.meta.json")
	if err != nil {
		meta, _ = os.ReadFile("../../web/i18n-meta/en.meta.json")
	}
	for _, line := range strings.Split(string(meta), "\n") {
		if strings.Contains(line, `"reports.tips.payee_remove_confirm_paid"`) && !strings.Contains(line, `"review": "legal"`) {
			t.Error("payee_remove_confirm_paid must be review: legal")
		}
	}
}

// F6: the card falls back to a translated message on a network or 5xx failure.
func TestF6_CardHasDataFailedFallback(t *testing.T) {
	mux, ar, _, _ := newPayeeManageEnv(t)
	_, _, _ = ar.EnsurePayee(t.Context(), "Ann Lee")
	tab := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	if !strings.Contains(tab, `data-failed="The change was not saved. Try again."`) {
		t.Error("the card needs a data-failed fallback")
	}
	if strings.Contains(tab, "fail('')") {
		t.Error("a network error must not show an empty alert")
	}
}

// F4: a plugin suggestion naming a retired payee id is dropped.
func TestF4_SuggestionNamingRetiredPayeeIsDropped(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim lee~kept1','Kim Lee Retired','payee',0),('live1','payee:ann lee','Ann Lee Live','payee',0)`); err != nil {
		t.Fatal(err)
	}
	installTipsSuggester(t, dp.Db, "tips-ok", true,
		`{"suggestions":[{"user_id":"kept1","amount_minor":1234,"currency":"GBP"},{"user_id":"live1","amount_minor":500,"currency":"GBP"}]}`, nil)
	today := time.Now().Format("2006-01-02")
	body := getWithUser(mux, "/api/reports/tips-suggestions?from="+today+"&to="+today, fixMgr).Body.String()
	if strings.Contains(body, "Kim Lee Retired") || strings.Contains(body, `value="kept1"`) || strings.Contains(body, `data-minor="1234"`) {
		t.Fatalf("a retired payee must not be suggested: %s", body)
	}
	if !strings.Contains(body, "Ann Lee Live") {
		t.Fatalf("a live payee is still suggested: %s", body)
	}
}
