package pages

// The terms change notice gate (ADR-0289): a sibling of noticeReadGate. It
// sends a signed-in manager to the notice page at the first admin page they
// open, once per session and within the cadence of termsnotice.Due (at most
// once a day, not after three "Later").
//
// It never blocks a sale: only a real page navigation is redirected, the
// exemption list is the name-shop gate's (sale screen, tables, orders,
// refunds, journal, shifts, self-order, kitchen display, APIs, fragments,
// assets, help), and it does nothing while a basket holds a line or a tender
// is pending. A cashier is never redirected. The earlier gates run first, so
// a manager gets at most one prompt per navigation.

import (
	"net/http"
	"net/url"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

func termsNoticeGate(next http.Handler, d *common.Deps) http.Handler {
	prompted := newPromptedSessions(256)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Waiting is an in-memory flag: with no open notice (every till
		// today) the gate costs one atomic read and no query.
		if !termsnotice.Waiting() || !nameShopGateCandidate(r) ||
			r.URL.Path == termsnotice.PathPage || r.URL.Path == noticeread.PathPage {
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
		ns, st := loadTermsNotices(r.Context(), d)
		dec := termsnotice.Due(ns, st, termsNoticeNow(), termsNoticeFlags(r, d))
		if !dec.Prompt {
			next.ServeHTTP(w, r)
			return
		}
		prompted.add(key)
		nameShopRedirect(w, r, termsnotice.PathPage+"?prompt=1&id="+url.QueryEscape(dec.NoticeID)+"&next="+url.QueryEscape(r.URL.RequestURI()))
	})
}
