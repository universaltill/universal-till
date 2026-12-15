package pages

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7319 (F9): a removed payee is rendered from the username marker in
// the viewer's own language, never from the stored display name.

const deFormerWorker = "Ehemaliger Mitarbeiter {code}"

// withDeBundle installs the real en bundle plus a test-local de pack that
// carries only the new key (the real de pack comes from Weblate, not this
// tree), and restores the real bundle afterwards.
func withDeBundle(t *testing.T) {
	t.Helper()
	en, err := readEnLocale()
	if err != nil {
		t.Fatal(err)
	}
	de, _ := json.Marshal(map[string]string{"reports.tips.payee_former_name_code": deFormerWorker})
	i18n, err := config.NewI18nFS(fstest.MapFS{
		"en.json": &fstest.MapFile{Data: en},
		"de.json": &fstest.MapFile{Data: de},
	}, "en")
	if err != nil {
		t.Fatal(err)
	}
	httpx.InitI18n(i18n, "en")
	t.Cleanup(func() {
		real, err := config.NewI18n("web/locales", "en")
		if err != nil {
			t.Errorf("restore the real locale bundle: %v", err)
			return
		}
		httpx.InitI18n(real, "en")
	})
}

// removedPayeeFixture: a payee with a tip allocation now and a pool
// collection recorded by it, then removed by an admin whose session is
// German. Returns the mux, deps and the id.
func removedPayeeFixture(t *testing.T) (*http.ServeMux, *common.Deps, string) {
	t.Helper()
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "TR")
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('adm7306','adm7306','Admin Seven','admin',1)`); err != nil {
		t.Fatal(err)
	}
	seedTipperRole(t, func(q string, a ...any) {
		if _, err := dp.Db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	})
	withDeBundle(t)
	ar := data.NewAuthRepo(dp.Db)
	id, _, _ := ar.EnsurePayee(t.Context(), "Sam Jones")
	now := time.Now()
	day := now.Format("2006-01-02")
	if _, err := dp.Db.Exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','',?,500,?,'',?)`, id, now.UTC().Format(time.RFC3339), day); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa2','yuzde_usulu_pool','pool1',?,300,?,'',?)`, id, now.UTC().Format(time.RFC3339), day); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO yuzde_usulu_pool_collections(id,amount_minor,collected_at,basis_note,recorded_by,local_date) VALUES('pool1',1000,?, '', ?, ?)`, now.UTC().Format(time.RFC3339), id, now.Format("2006-01-02")); err != nil {
		t.Fatal(err)
	}
	// AC1: removed from a German session.
	rec := postPayeeAction(mux, id, "remove?lang=de", url.Values{}, adminUser, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":false`) {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	return mux, dp, id
}

func TestRemovePayeeHandler_DeSessionStoresNeutral(t *testing.T) {
	mux, dp, id := removedPayeeFixture(t)
	_ = mux
	u, ok, _ := data.NewAuthRepo(dp.Db).GetUser(t.Context(), id)
	if !ok || u.DisplayName != "~"+id[:6] {
		t.Fatalf("stored display_name = %q, want the neutral %q (no locale text)", u.DisplayName, "~"+id[:6])
	}
}

// AC2: one ledger, two viewers; tips detail, Worker filter, yuzde detail +
// "recorded by", CSV worker column.
func TestTipsTab_RemovedPayeeLabelPerViewerLocale(t *testing.T) {
	mux, _, id := removedPayeeFixture(t)
	code := id[:6]
	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	for _, c := range []struct{ lang, label string }{
		{"en", "Former worker " + code},
		{"de", "Ehemaliger Mitarbeiter " + code},
	} {
		want := httpx.TM(c.lang, "reports.tips.payee_former_name_code", map[string]any{"code": opaqueCode(code)})
		if want != c.label {
			t.Fatalf("%s: TM = %q, want %q", c.lang, want, c.label)
		}
		tips := getWithUser(mux, "/ui/reports/tab/tips?lang="+c.lang, adminUser).Body.String()
		if !strings.Contains(tips, `<td>`+c.label+`</td>`) {
			t.Errorf("%s tips tab: detail row must show %q: %s", c.lang, c.label, tips)
		}
		if !regexp.MustCompile(`<option value="` + regexp.QuoteMeta(id) + `"[^>]*>` + regexp.QuoteMeta(c.label) + `</option>`).MatchString(tips) {
			t.Errorf("%s: Worker filter option for %s missing %q", c.lang, id, c.label)
		}
		yz := getWithUser(mux, "/ui/reports/tab/yuzde-usulu?lang="+c.lang, adminUser).Body.String()
		if strings.Count(yz, c.label) < 2 {
			t.Errorf("%s yuzde tab: want label in detail Worker and recorded-by, got %d", c.lang, strings.Count(yz, c.label))
		}
		csv := getWithUser(mux, "/api/reports/worker-allocations/export?from="+yesterday+"&to="+tomorrow+"&lang="+c.lang, adminUser).Body.String()
		if !strings.Contains(csv, c.label+",") {
			t.Errorf("%s csv: worker column lacks %q:\n%s", c.lang, c.label, csv)
		}
		other := "Ehemaliger Mitarbeiter"
		if c.lang == "de" {
			other = "Former worker"
		}
		if strings.Contains(tips, other) || strings.Contains(csv, other) {
			t.Errorf("%s: other locale's label leaked", c.lang)
		}
	}
	_ = today
}

// AC3: stored text (foreign or garbled) is ignored for a removed row.
func TestTipsTab_LegacyStoredTextIgnored(t *testing.T) {
	mux, dp, id := removedPayeeFixture(t)
	for _, stored := range []string{"Ehemaliger Mitarbeiter abc123", "%!s(MISSING)", "Former worker %!(EXTRA string=x)"} {
		if _, err := dp.Db.Exec(`UPDATE users SET display_name=? WHERE id=?`, stored, id); err != nil {
			t.Fatal(err)
		}
		tips := getWithUser(mux, "/ui/reports/tab/tips?lang=en", adminUser).Body.String()
		if !strings.Contains(tips, "Former worker "+id[:6]) {
			t.Errorf("stored %q: want the viewer-locale label", stored)
		}
		if strings.Contains(tips, "Ehemaliger") || strings.Contains(tips, "%!") {
			t.Errorf("stored %q leaked into the page", stored)
		}
	}
}

// AC4: a join-kept retired payee (username payee:<name>~<id>) keeps its name.
func TestTipsTab_JoinKeptPayeeKeepsRealName(t *testing.T) {
	mux, dp, _ := removedPayeeFixture(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('keep1','payee:kay kept~keep1','Kay Kept','payee',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa3','tip','','keep1',200,?,'',?)`, time.Now().UTC().Format(time.RFC3339), time.Now().Format("2006-01-02")); err != nil {
		t.Fatal(err)
	}
	tips := getWithUser(mux, "/ui/reports/tab/tips?lang=de", adminUser).Body.String()
	if !strings.Contains(tips, "Kay Kept") || strings.Contains(tips, "Ehemaliger Mitarbeiter keep1") {
		t.Fatalf("join-kept payee must show its real name: %s", tips)
	}
}

// AC5 (pages side): a follower's resolver ignores whatever text the bundle
// carried and uses its own locale.
func TestWorkerDisplayName_FollowerRendersOwnLocale(t *testing.T) {
	chdirRoot(t)
	withDeBundle(t)
	u := data.UserRow{ID: "abcdef123", Username: "payee:", DisplayName: "Ehemaliger Mitarbeiter zzz", Role: data.PayeeRole, Retired: true}
	if got := workerDisplayName("en", u); got != "Former worker abcdef" {
		t.Errorf("en: %q", got)
	}
	if got := workerDisplayName("de", u); got != "Ehemaliger Mitarbeiter abcdef" {
		t.Errorf("de: %q", got)
	}
	live := data.UserRow{ID: "x1", Username: "payee:ann", DisplayName: "Ann", Role: data.PayeeRole}
	if got := workerDisplayName("de", live); got != "Ann" {
		t.Errorf("live payee: %q", got)
	}
}

// An id whose first six characters are all digits must not be grouped or
// digit-shaped as a number ("569434" must never become "569,434").
func TestWorkerDisplayName_AllDigitCodeStaysVerbatim(t *testing.T) {
	chdirRoot(t)
	withDeBundle(t)
	u := data.UserRow{ID: "569434aa-0000", Username: "payee:", Role: data.PayeeRole, Retired: true}
	if got := workerDisplayName("en", u); got != "Former worker 569434" {
		t.Errorf("en: %q", got)
	}
	if got := workerDisplayName("de", u); got != "Ehemaliger Mitarbeiter 569434" {
		t.Errorf("de: %q", got)
	}
}
