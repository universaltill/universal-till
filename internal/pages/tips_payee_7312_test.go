package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
)

// ut-docs#7312: the 403 of both tips handlers is a translated sentence, in
// every locale (an untranslated locale falls back, never to raw English code
// text).
func TestPayeeForbiddenIsTranslated_C9(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, _ := newReportsPageTestDeps(t)
	const raw = "worker_allocation permission required"
	cashier := &auth.User{ID: "u1", Role: "cashier"}
	for _, lang := range []string{"", "?lang=xx"} {
		create := httptest.NewRequest(http.MethodPost, "/api/reports/tips-payees"+lang, strings.NewReader(url.Values{"label": {"Sam"}}.Encode()))
		create.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		create = auth.WithUser(create, *cashier)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, create)
		recs := map[string]*httptest.ResponseRecorder{"create": rec}
		sreq := auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/reports/tips-suggestions"+lang+map[bool]string{true: "&", false: "?"}[lang != ""]+"from=2000-01-01&to=2000-01-02", nil), *cashier)
		srec := httptest.NewRecorder()
		mux.ServeHTTP(srec, sreq)
		recs["suggest"] = srec
		for name, r := range recs {
			body := r.Body.String()
			if r.Code != http.StatusForbidden {
				t.Fatalf("%s%s: %d, want 403", name, lang, r.Code)
			}
			if strings.Contains(body, raw) || strings.TrimSpace(body) == "" {
				t.Fatalf("%s%s: body %q must be the translated text, not %q", name, lang, body, raw)
			}
		}
	}
}

// ut-docs#7312: a login user that already holds the key payee:<name> is a
// translated 409 the manager can act on, never a 500.
func TestPayeeKeyHeldByLoginUserIs409_C9(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('w2','payee:sam jones','Someone Else','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	rec := postPayee(mux, "Sam Jones", &auth.User{ID: "mgr1", Role: "manager"})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "A till user already uses this name") {
		t.Fatalf("code %d body %q, want 409 with the key-held sentence", rec.Code, rec.Body.String())
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT count(*) FROM users WHERE role='payee'`).Scan(&n)
	if n != 0 {
		t.Fatalf("payee rows = %d, want 0", n)
	}
}

// ut-docs#7312 (review): an empty label is the translated name sentence too,
// so every create refusal the contract lists is a sentence, never raw text.
func TestPayeeEmptyLabelIsTranslated_C9(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, _ := newReportsPageTestDeps(t)
	rec := postPayee(mux, "  ", &auth.User{ID: "mgr1", Role: "manager"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "The name is empty") {
		t.Fatalf("code %d body %q, want 400 with the name sentence", rec.Code, rec.Body.String())
	}
}
