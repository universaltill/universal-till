package pages

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/shellguard"
)

// ADR-0235 D5 (ut-docs#7093 review R3), through the REAL Init chain: on the
// on-reader app a loopback request without the per-process shell cookie gets
// the guard's 403 before any handler runs, with auth on and with UT_AUTH=off
// (both branches of Init wrap the chain). The shellguard package pins the
// middleware itself; this pins that Init actually installs it, so removing
// the wrap in init.go fails here.
func TestInit_ReaderShellCookieGuardsTheRealHandler(t *testing.T) {
	const loopback = "127.0.0.1:50000"
	for _, authOff := range []bool{false, true} {
		name := "auth-on"
		if authOff {
			name = "auth-off"
			t.Setenv("UT_AUTH", "off")
		}
		t.Run(name, func(t *testing.T) {
			t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelReader))
			h := initHandlerForGuard(t, &config.Config{AuthDisabled: authOff})

			for _, c := range []struct{ method, path string }{
				{http.MethodGet, "/"}, {http.MethodGet, "/login"}, {http.MethodPost, "/api/auth/login"},
				{http.MethodGet, "/api/sync/ping"}, {http.MethodGet, "/public/reader.js"},
				{http.MethodPost, "/pay/tap/cancel"}, {http.MethodPost, "/healthz"},
			} {
				if got := guardCode(h, loopback, c.method, c.path); got != guardRefused {
					t.Errorf("reader, no cookie: %s %s = %d, want the shell guard's 403", c.method, c.path, got)
				}
			}
			// The shell's readiness poll runs before the cookie is installed.
			if got := guardCode(h, loopback, http.MethodGet, "/healthz"); got == guardRefused {
				t.Error("reader: GET /healthz must stay exempt from the shell cookie")
			}
			// With the shell's cookie the same request reaches the app.
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = loopback
			r.AddCookie(&http.Cookie{Name: shellguard.CookieName, Value: shellguard.Value()})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code == http.StatusForbidden && rec.Body.String() == http.StatusText(http.StatusForbidden)+"\n" {
				t.Error("reader, with the shell cookie: GET / still refused by the guard")
			}
			// A wrong cookie is refused like no cookie.
			r = httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = loopback
			r.AddCookie(&http.Cookie{Name: shellguard.CookieName, Value: otherPin(t, shellguard.Value())})
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusForbidden {
				t.Errorf("reader, wrong cookie: GET / = %d, want 403", rec.Code)
			}
		})
	}
}

// Flag off (the default channel), the same Init chain lets a cookie-less
// loopback request through: the guard is a pass-through on every other build.
func TestInit_ShellCookieGuardIsOffByDefault(t *testing.T) {
	h := initHandlerForGuard(t, &config.Config{})
	if got := guardCode(h, "127.0.0.1:50000", http.MethodGet, "/login"); got == guardRefused {
		t.Fatal("default channel: GET /login refused by a guard; the shell cookie must be off")
	}
}
