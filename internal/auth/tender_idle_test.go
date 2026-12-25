package auth

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ut-docs#8740: the customer may take minutes on the card machine while the
// till's own POST /api/pos/tender is open. A session must not idle-lock under
// its own running tender: the cashier would land on the keypad, find the old
// basket and could ring it up again.

// tenderRig is a till whose tender handler blocks until release is closed.
func tenderRig(t *testing.T) (db *sql.DB, svc *Service, h http.Handler, token string, start func(method, path, tok string) (release func())) {
	t.Helper()
	db = openAuthTestDB(t)
	seedOperator(t, db, "op1", "cashier", "1234")
	seedOperator(t, db, "op2", "cashier", "5678")
	svc = NewService(db)
	svc.SetIdleLockMinutes(1)
	token = loginFor(t, svc, "1234")
	entered, leave := make(chan struct{}, 4), make(chan struct{})
	h = Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Block") == "1" {
			entered <- struct{}{}
			<-leave
		}
		w.WriteHeader(http.StatusOK)
	}), svc)
	start = func(method, path, tok string) func() {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Test-Block", "1")
		req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
		// The client may be gone when the tender ends; its end still counts.
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
		}()
		<-entered
		cancel()
		return func() { leave <- struct{}{}; <-done }
	}
	return db, svc, h, token, start
}

func TestRunningTenderKeepsItsOwnSession(t *testing.T) {
	db, svc, h, token, start := tenderRig(t)
	audits := 0
	svc.SetIdleLockAudit(func(context.Context, string) { audits++ })
	release := start(http.MethodPost, "/api/pos/tender", token)

	setLastSeen(t, db, 5*time.Minute)
	for _, p := range []string{"/ui/net-status", "/ui/sync-chip"} {
		if rec := htmxGet(h, p, token); rec.Code != http.StatusOK {
			t.Fatalf("poll %s during the session's own tender: got %d, want 200", p, rec.Code)
		}
	}
	// The polls did not count as activity.
	if ago := lastSeenAgo(t, db); ago < 5*time.Minute-5*time.Second {
		t.Fatalf("a poll during the tender moved last_seen to %v ago", ago)
	}
	release()

	// The end of the tender is activity: the window starts again ...
	if ago := lastSeenAgo(t, db); ago > 5*time.Second {
		t.Fatalf("the end of the tender must refresh last_seen, it is %v ago", ago)
	}
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusOK {
		t.Fatalf("poll right after the tender: got %d, want 200", rec.Code)
	}
	if audits != 0 {
		t.Fatalf("idle-lock audited %d times during the tender", audits)
	}
	// ... and then the lock works as before, polls or not.
	setLastSeen(t, db, 2*time.Minute)
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("idle after the tender: got %d, want 401", rec.Code)
	}
	if audits != 1 {
		t.Fatalf("idle-lock audits = %d, want 1", audits)
	}
}

func TestTwoTendersOnOneSession(t *testing.T) {
	db, _, h, token, start := tenderRig(t)
	first := start(http.MethodPost, "/api/pos/tender", token)
	second := start(http.MethodPost, "/api/pos/tender", token)
	first() // one of the two handlers returns; the other still runs
	setLastSeen(t, db, 5*time.Minute)
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusOK {
		t.Fatalf("one tender still runs: got %d, want 200", rec.Code)
	}
	second()
	setLastSeen(t, db, 5*time.Minute)
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no tender runs any more: got %d, want 401", rec.Code)
	}
}

// Only the session's OWN running POST /api/pos/tender counts.
func TestIdleLockStillFiresWithoutAnOwnTender(t *testing.T) {
	for _, c := range []struct{ name, method, path, pin string }{
		{"another operator's tender", http.MethodPost, "/api/pos/tender", "5678"},
		{"a GET of the tender path", http.MethodGet, "/api/pos/tender", "1234"},
		{"another long request", http.MethodPost, "/api/import", "1234"},
		{"a longer path", http.MethodPost, "/api/pos/tender/x", "1234"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, svc, h, token, start := tenderRig(t)
			release := start(c.method, c.path, loginFor(t, svc, c.pin))
			defer release()
			if c.pin == "1234" { // the long request itself used a second session
				token = loginFor(t, svc, c.pin)
			}
			setLastSeen(t, db, 2*time.Minute)
			if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusUnauthorized {
				t.Fatalf("got %d, want 401", rec.Code)
			}
		})
	}
}

func TestLongRequestThatIsNoTenderDoesNotKeepItsSession(t *testing.T) {
	db, _, h, token, start := tenderRig(t)
	release := start(http.MethodPost, "/api/import", token)
	defer release()
	setLastSeen(t, db, 2*time.Minute)
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

// A tender sent on a session that is already idle past the window is refused:
// it cannot revive it.
func TestTenderDoesNotReviveAnIdleSession(t *testing.T) {
	db, _, h, token, _ := tenderRig(t)
	setLastSeen(t, db, 2*time.Minute)
	if rec := boardReq(h, http.MethodPost, "/api/pos/tender", "/", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", rec.Code)
	}
}

// Lock (a person's choice) works during a tender, and the tender's end does
// not bring the session back. The idle verdict of another window does not lock.
func TestLockDuringTender(t *testing.T) {
	_, svc, h, token, start := tenderRig(t)
	release := start(http.MethodPost, "/api/pos/tender", token)
	if svc.IdleLock(context.Background(), token) {
		t.Fatal("an idle verdict must not lock a session whose tender runs")
	}
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusOK {
		t.Fatalf("after a refused idle verdict: got %d, want 200", rec.Code)
	}
	svc.Logout(context.Background(), token)
	release()
	if rec := htmxGet(h, "/ui/net-status", token); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a locked session came back after the tender: %d", rec.Code)
	}
}
