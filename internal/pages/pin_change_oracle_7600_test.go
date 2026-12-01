package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
)

// ut-docs#7600: "that PIN is taken" is an oracle for other users' PINs, and a
// non-taken guess succeeds (and so resets the failure count), so only a rate cap
// closes it: 5 PIN changes per user per rolling 24 hours.

func TestPINChange_OracleCappedPerUserPer24h(t *testing.T) {
	mux, svc, d := newFullAuthDeps(t)
	uid := seedOperator(t, svc, "cash", "cashier", "1111")
	seedOperator(t, svc, "boss", "manager", "4057")
	u := auth.User{ID: uid, Role: "cashier", DisplayName: "cash"}
	cur := "1111"
	change := func(newPIN string) *httptest.ResponseRecorder {
		return postForm(mux, "/api/pin/change", url.Values{"current_pin": {cur}, "new_pin": {newPIN}, "new_pin2": {newPIN}}, &u)
	}

	// A taken answer inside the cap is a counted, audited event.
	if rec := change("4057"); rec.Header().Get("Location") != "/pin?err=users.error.pin_taken" {
		t.Fatalf("taken: loc=%q", rec.Header().Get("Location"))
	}
	if got := auditCount(t, d.Db, "pin_change_taken"); got != 1 {
		t.Fatalf("pin_change_taken audit rows = %d, want 1", got)
	}
	// 4 more processed changes (the taken one above was the 1st of 5).
	for i := 2; i <= 5; i++ {
		next := fmt.Sprintf("%04d", 2000+i)
		if rec := change(next); rec.Header().Get("Location") != "/login" {
			t.Fatalf("change %d: loc=%q", i, rec.Header().Get("Location"))
		}
		cur = next
	}
	// Changes 6..58, with guess #10 = the manager's PIN: all refused by the cap,
	// never answered "taken".
	for i := 6; i <= 58; i++ {
		guess := fmt.Sprintf("%04d", 3000+i)
		if i == 10 {
			guess = "4057"
		}
		rec := change(guess)
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != "/pin?err=auth.error.pin_change_limit" {
			t.Fatalf("change %d: code=%d loc=%q, want the daily limit", i, rec.Code, loc)
		}
	}
	if _, _, err := svc.Login(t.Context(), cur); err != nil {
		t.Fatalf("PIN must be unchanged after the capped attempts: %v", err)
	}
	// After 24 hours the window has passed.
	if _, err := d.Db.Exec(`UPDATE audit_log SET created_at = '2000-01-01T00:00:00Z' WHERE action IN ('pin_changed','pin_change_taken')`); err != nil {
		t.Fatal(err)
	}
	if rec := change("5151"); rec.Header().Get("Location") != "/login" {
		t.Fatalf("after the window: loc=%q, want a processed change", rec.Header().Get("Location"))
	}
}

func TestUsersPINSet_CappedPerTargetPer24h(t *testing.T) {
	mux, svc, d := newAuthTestMux(t)
	repo := svc.Repo()
	adminID, _ := repo.CreateUser(t.Context(), "boss", "Boss", "admin")
	adminHash, _ := auth.HashPIN("9876")
	if err := repo.SetUserPIN(t.Context(), adminID, adminHash); err != nil {
		t.Fatal(err)
	}
	admin := auth.User{ID: adminID, Role: "admin", DisplayName: "Boss"}
	targetID, _ := repo.CreateUser(t.Context(), "jo", "Jo", "cashier")
	set := func(pin string) *httptest.ResponseRecorder {
		return postForm(mux, "/api/users/"+targetID+"/pin", url.Values{"pin": {pin}}, &admin)
	}
	// The admin's own PIN is taken: counted and audited against the target.
	if rec := set("9876"); !strings.Contains(rec.Body.String(), httpx.T("en", "users.error.pin_taken")) {
		t.Fatalf("taken: %s", rec.Body.String())
	}
	if got := auditCount(t, d.Db, "user_pin_set_taken"); got != 1 {
		t.Fatalf("user_pin_set_taken audit rows = %d, want 1", got)
	}
	for i := 2; i <= 5; i++ {
		if rec := set(fmt.Sprintf("%04d", 2000+i)); rec.Code != http.StatusOK || rec.Header().Get("X-UT-Response") == "refused" {
			t.Fatalf("set %d: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	for i := 6; i <= 8; i++ {
		guess := fmt.Sprintf("%04d", 3000+i)
		if i == 7 {
			guess = "9876"
		}
		rec := set(guess)
		if rec.Header().Get("X-UT-Response") != "refused" || !strings.Contains(rec.Body.String(), httpx.T("en", "auth.error.pin_change_limit")) {
			t.Fatalf("set %d: want the daily limit, got %d %s", i, rec.Code, rec.Body.String())
		}
	}
}
