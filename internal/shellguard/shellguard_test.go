package shellguard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
)

func serve(t *testing.T, method, path, cookie string) int {
	t.Helper()
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = "127.0.0.1:5555"
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestOffByDefault_PassThroughOnEveryOtherChannel(t *testing.T) {
	for _, c := range []buildinfo.InstallChannel{buildinfo.ChannelSideload, buildinfo.ChannelPlay, buildinfo.ChannelAppStore, buildinfo.ChannelDirect} {
		restore := buildinfo.OverrideChannelForTest(c)
		if got := serve(t, "GET", "/api/anything", ""); got != 204 {
			t.Errorf("%s: no cookie = %d, want 204 (guard must be off)", c, got)
		}
		restore()
	}
}

func TestReader_RequiresCookieOnEveryPathExceptHealthz(t *testing.T) {
	defer buildinfo.OverrideChannelForTest(buildinfo.ChannelReader)()
	good := Value()
	if len(good) != 64 {
		t.Fatalf("cookie value length = %d, want 64 hex chars", len(good))
	}
	for _, p := range []string{"/", "/api/sync/pull", "/o/abc", "/public/app.js", "/api/recovery/retry", "/healthz/", "/healthz/x", "/api/pos/tender"} {
		if got := serve(t, "GET", p, ""); got != 403 {
			t.Errorf("GET %s without cookie = %d, want 403", p, got)
		}
		if got := serve(t, "GET", p, "wrong"); got != 403 {
			t.Errorf("GET %s wrong cookie = %d, want 403", p, got)
		}
		if got := serve(t, "GET", p, good); got != 204 {
			t.Errorf("GET %s right cookie = %d, want 204", p, got)
		}
	}
	if got := serve(t, "GET", "/healthz", ""); got != 204 {
		t.Errorf("GET /healthz = %d, want exempt", got)
	}
	if got := serve(t, "POST", "/healthz", ""); got != 403 {
		t.Errorf("POST /healthz = %d, want 403 (only GET is exempt)", got)
	}
}

func TestValue_StableForTheProcessAndNeverLogged(t *testing.T) {
	a, b := Value(), Value()
	if a != b || a == "" {
		t.Fatalf("value must be stable and non-empty: %q %q", a, b)
	}
	if got := logging.Redact("cookie seen " + a + " in a line"); strings.Contains(got, a) {
		t.Errorf("shell cookie not redacted: %q", got)
	}
	if got := logging.Redact("odd shape x" + a[:20] + a[20:] + "y"); strings.Contains(got, a) {
		t.Errorf("embedded value not redacted: %q", got)
	}
}
