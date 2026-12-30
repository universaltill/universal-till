package pages

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7320: Worker filter lists a payee only when this till's payouts
// name it; per-row labels and prefill on the Payout-only workers card; a
// failed list read shows an error line instead of silently hiding the card.

func TestWorkerFilterOptions_7320(t *testing.T) {
	payee := data.UserRow{ID: "p-named", Username: "sam", DisplayName: "Sam", Role: data.PayeeRole}
	unnamed := data.UserRow{ID: "p-unnamed", Username: "ann", DisplayName: "Ann", Role: data.PayeeRole}
	removed := data.UserRow{ID: "abcdef123456", Username: "payee:", DisplayName: "~abcdef", Role: data.PayeeRole, Retired: true}
	till := data.UserRow{ID: "u1", Username: "kim", DisplayName: "Kim", Role: "cashier", IsActive: true}
	users := []data.UserRow{payee, unnamed, removed, till}
	names := func(o []workerFilterOption) []string {
		var s []string
		for _, x := range o {
			s = append(s, x.ID)
		}
		return s
	}
	got := names(workerFilterOptions("en", users, map[string]bool{"p-named": true, "abcdef123456": true}))
	want := []string{"p-named", "abcdef123456", "u1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("named set: got %v, want %v", got, want)
	}
	opts := workerFilterOptions("en", users, map[string]bool{"abcdef123456": true})
	if opts[0].Name != "Former worker abcdef" {
		t.Fatalf("removed+named label = %q", opts[0].Name)
	}
	if all := names(workerFilterOptions("en", users, nil)); len(all) != 4 {
		t.Fatalf("nil set must list everyone, got %v", all)
	}
	if none := names(workerFilterOptions("en", users, map[string]bool{})); len(none) != 1 || none[0] != "u1" {
		t.Fatalf("empty set: got %v, want only the till user", none)
	}
}

func filterSelect(body string) string {
	m := regexp.MustCompile(`(?s)<select[^>]*name="cashier"[^>]*>.*?</select>`).FindString(body)
	return m
}

func TestTabs_WorkerFilterHidesUnpaidPayee_7320(t *testing.T) {
	mux, ar, exec, _ := newPayeeManageEnv(t)
	paid, _, _ := ar.EnsurePayee(t.Context(), "Paid Pat")
	unpaid, _, _ := ar.EnsurePayee(t.Context(), "Unpaid Una")
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('shell1','payee:~shell1','~shell1','payee',0)`)
	now := time.Now()
	exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','',?,500,?,'',?)`,
		paid, now.UTC().Format(time.RFC3339), now.Format("2006-01-02"))
	for _, tab := range []string{"/ui/reports/tab/tips", "/ui/reports/tab/yuzde-usulu"} {
		rec := getWithUser(mux, tab, adminUser)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", tab, rec.Code)
		}
		sel := filterSelect(rec.Body.String())
		if sel == "" {
			t.Fatalf("%s: no Worker filter select", tab)
		}
		if !strings.Contains(sel, `value="`+paid+`"`) {
			t.Errorf("%s: the paid payee must be listed", tab)
		}
		if strings.Contains(sel, `value="`+unpaid+`"`) || strings.Contains(sel, "shell1") {
			t.Errorf("%s: an unpaid payee / shell must not be listed: %s", tab, sel)
		}
		if !strings.Contains(sel, `value="adm7306"`) {
			t.Errorf("%s: a till user must still be listed", tab)
		}
	}
}

func TestTipsPayeeCard_PrefillAndLabels(t *testing.T) {
	mux, ar, exec, _ := newPayeeManageEnv(t)
	a, _, err := ar.EnsurePayee(t.Context(), `O'Brien <b>`)
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := ar.EnsurePayee(t.Context(), "Sam Jones")
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('kept1','payee:kim~kept1','Kim Lee','payee',0)`)
	body := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	card := body[strings.Index(body, `id="tips-payee-manage"`):]
	if strings.Contains(card, `<b>`) && strings.Contains(card, `value="O'Brien <b>"`) {
		t.Fatal("name not escaped")
	}
	for _, id := range []string{a, b} {
		row := regexp.MustCompile(`(?s)<li class="payee-manage-row"[^>]*data-id="` + id + `">.*?</li>`).FindString(card)
		if row == "" {
			t.Fatalf("row %s missing", id)
		}
		in := regexp.MustCompile(`<input[^>]*data-payee-newname[^>]*>`).FindString(row)
		if !strings.Contains(in, ` value="`) || strings.Contains(in, "placeholder=") {
			t.Errorf("input must prefill and drop the placeholder: %s", in)
		}
	}
	if !strings.Contains(card, `value="O&#39;Brien &lt;b&gt;"`) {
		t.Errorf("prefill not HTML-escaped:\n%s", card)
	}
	labels := regexp.MustCompile(`aria-label="([^"]*)"`).FindAllStringSubmatch(card[strings.Index(card, "<ul"):strings.Index(card, "</ul>")], -1)
	seen := map[string]bool{}
	for _, m := range labels {
		if seen[m[1]] {
			t.Errorf("duplicate aria-label %q", m[1])
		}
		seen[m[1]] = true
	}
	// two live rows x (input, correct, remove) + retired row x remove = 7 labels.
	if len(labels) != 7 {
		t.Fatalf("got %d aria-labels, want 7: %v", len(labels), labels)
	}
	for _, want := range []string{"Sam Jones", "Kim Lee"} {
		n := 0
		for l := range seen {
			if strings.Contains(l, want) {
				n++
			}
		}
		if n == 0 {
			t.Errorf("no label contains %q", want)
		}
	}
	kept := regexp.MustCompile(`(?s)data-id="kept1">.*?</li>`).FindString(card)
	if !strings.Contains(kept, `aria-label="Remove payee: Kim Lee"`) {
		t.Errorf("the retired row's Remove must be labelled: %s", kept)
	}
}

func TestTipsTab_ManagedPayeesError_ShowsLine(t *testing.T) {
	mux, ar, exec, _ := newPayeeManageEnv(t)
	_, _, _ = ar.EnsurePayee(t.Context(), "Sam Jones")
	exec(`DROP TABLE payee_kept_local`)
	rec := getWithUser(mux, "/ui/reports/tab/tips", adminUser)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("tab must still render: %d", rec.Code)
	}
	if !strings.Contains(body, "<table") {
		t.Error("the detail table must still render")
	}
	if !strings.Contains(body, `id="tips-payee-manage"`) {
		t.Fatal("the card must stay visible")
	}
	line := regexp.MustCompile(`<p[^>]*data-payee-manage-error[^>]*>[^<]*</p>`).FindString(body)
	if line == "" || strings.Contains(line, " hidden") || !strings.Contains(line, "role=\"alert\"") ||
		!strings.Contains(line, "could not be loaded") {
		t.Fatalf("error line must be visible, translated: %q", line)
	}
}
