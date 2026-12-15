package recovery

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/shellguard"
)

// ADR-0235: on the on-reader app the recovery mux needs the shell cookie on
// every path but GET /healthz; elsewhere it is unchanged.
func TestRecoveryHandler_ReaderNeedsShellCookie(t *testing.T) {
	h := newHandler(testConfig(t, "127.0.0.1:0"), Failure{Kind: KindMigration}, false, nil, make(chan struct{}, 1))
	do := func(method, path string, withCookie bool) int {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = "127.0.0.1:4000"
		if withCookie {
			req.AddCookie(&http.Cookie{Name: shellguard.CookieName, Value: shellguard.Value()})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := do("GET", "/", false); got != 200 {
		t.Fatalf("flag off: page = %d, want 200", got)
	}
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	for _, c := range []struct{ m, p string }{{"GET", "/"}, {"POST", "/api/recovery/retry"}, {"GET", "/safe-mode"}} {
		if got := do(c.m, c.p, false); got != 403 {
			t.Errorf("%s %s without cookie = %d, want 403", c.m, c.p, got)
		}
	}
	if got := do("GET", "/healthz", false); got == 403 {
		t.Errorf("/healthz must stay exempt, got 403")
	}
	if got := do("GET", "/", true); got != 200 {
		t.Errorf("page with cookie = %d, want 200", got)
	}
}
