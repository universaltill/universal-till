// Package shellguard keeps other apps on the same device out of the till's
// loopback port (ADR-0235 Decision 5). It only acts on the on-reader app
// (buildinfo.OnReaderApp); on every other build Middleware is a pass-through,
// so the default is OFF.
//
// Other apps can reach 127.0.0.1:<port>, and languard treats loopback as "this
// machine". On the reader the port is a fixed, well-known one, so each
// request must also carry a per-process random cookie that only the shell
// (same process) can read: Go generates it once, the Kotlin shell fetches it
// through one gomobile call and installs it in the WebView's CookieManager.
// The value is never in a URL, a log or the diagnostics stream.
package shellguard

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sync"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
)

// CookieName is the cookie the shell installs.
const CookieName = "ut_shell"

var (
	once  sync.Once
	value string
)

// Value is this process's shell cookie value (64 hex chars, 256 bits of
// crypto/rand), created on first use and kept for the life of the process, so
// the in-process server restart keeps the WebView's cookie valid. It is
// registered with the log redactor before it is ever returned.
func Value() string {
	once.Do(func() {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			// No entropy: leave the value empty; Middleware then refuses
			// every request (fail closed) instead of accepting a guessable one.
			logging.L().Errorf("shellguard: no random source; the reader UI stays closed")
			return
		}
		value = hex.EncodeToString(b)
		logging.RegisterSecret(value)
	})
	return value
}

// Middleware wraps next. On the on-reader app every request except
// GET /healthz needs the shell cookie, else 403 (the shell's own readiness
// poll uses /healthz before the cookie is installed). The exemption is that
// one exact path and method: not languard's LAN surface. Elsewhere it passes
// everything through.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !buildinfo.OnReaderApp() || allowed(r) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
	})
}

func allowed(r *http.Request) bool {
	if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
		return true
	}
	want := Value()
	if want == "" {
		return false
	}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(want)) == 1
}
