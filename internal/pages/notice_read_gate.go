package pages

// The "notice read" gate (ut-docs#7716): a sibling of nameShopGate. It
// offers a manager the notice-read page (a normal page, never a dialog) on
// their first admin navigation, within the cadence of noticeread.Due. It
// never blocks a sale: only a real page navigation of a signed-in manager on
// a MAIN till is redirected, and the exemption list is the name-shop gate's
// (sale screen, tables, orders, self-order, kitchen display, APIs, fragments,
// assets, help), so it never appears over a sale or for a cashier or on a
// customer page. Name-shop wins: it runs first, so at most one prompt.

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// promptedSessions remembers which sessions were already sent to the page
// (a bounded in-memory FIFO: at most max entries, oldest dropped).
type promptedSessions struct {
	mu    sync.Mutex
	max   int
	order []string
	set   map[string]struct{}
}

func newPromptedSessions(max int) *promptedSessions {
	return &promptedSessions{max: max, set: make(map[string]struct{}, max)}
}

func (p *promptedSessions) has(k string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.set[k]
	return ok
}

func (p *promptedSessions) add(k string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.set[k]; ok {
		return
	}
	if len(p.order) >= p.max {
		delete(p.set, p.order[0])
		p.order = p.order[1:]
	}
	p.order = append(p.order, k)
	p.set[k] = struct{}{}
}

// sessionKey is a hash of the session cookie and user, never the token.
func sessionKey(r *http.Request, u auth.User) string {
	tok := ""
	if c, err := r.Cookie(auth.CookieName); err == nil {
		tok = c.Value
	}
	sum := sha256.Sum256([]byte(tok + "|" + u.ID))
	return hex.EncodeToString(sum[:8])
}

// noticeReadFlags are the caller facts the cadence needs.
func noticeReadFlags(r *http.Request, d *common.Deps) noticeread.Flags {
	return noticeread.Flags{
		Manager: canPerform(d, r, "settings"),
		Main:    !tillFollowsMain(r.Context(), d),
		Demo:    d.Cfg != nil && d.Cfg.Demo,
	}
}

func noticeReadGate(next http.Handler, d *common.Deps) http.Handler {
	prompted := newPromptedSessions(256)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !nameShopGateCandidate(r) || r.URL.Path == noticeread.PathPage {
			next.ServeHTTP(w, r)
			return
		}
		u, ok := auth.FromContext(r.Context())
		if !ok || !canPerform(d, r, "settings") {
			next.ServeHTTP(w, r)
			return
		}
		if done, _, err := d.Settings.Get(r.Context(), "setup.completed"); err != nil || done != "true" {
			next.ServeHTTP(w, r)
			return
		}
		key := sessionKey(r, u)
		if prompted.has(key) {
			next.ServeHTTP(w, r)
			return
		}
		if !noticeread.Due(noticeread.Load(r.Context(), d.Settings), time.Now(), noticeReadFlags(r, d)).Prompt {
			next.ServeHTTP(w, r)
			return
		}
		prompted.add(key)
		nameShopRedirect(w, r, noticeread.PathPage+"?prompt=1&next="+url.QueryEscape(r.URL.RequestURI()))
	})
}
