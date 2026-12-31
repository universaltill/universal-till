package pages

// The terms change notice gate (ADR-0289): a sibling of noticeReadGate. It
// sends a signed-in manager to the notice page at the first admin page they
// open, once per session and within the cadence of termsnotice.Due (at most
// once a day, not after three "Later"). A shop that only sells never opens an
// admin page, so the page also opens right after a manager signs in
// (termsNoticeAfterSignIn), under the same cadence: whichever comes first
// uses up the day.
//
// It never blocks a sale: only a real page navigation is redirected, the
// exemption list is the name-shop gate's (sale screen, tables, orders,
// channel orders, refunds, journal, shifts, self-order, kitchen display, APIs, fragments,
// assets, help), and it does nothing while a basket holds a line or a tender
// is pending. A cashier is never redirected. The earlier gates run first, so
// a manager gets at most one prompt per navigation.

import (
	"context"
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
			r.URL.Path == noticeread.PathPage {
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
		if mustChooseTerms(r.Context(), d) { // the opening page asks (terms_opening.go)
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
		nameShopRedirect(w, r, termsNoticePromptURL(dec.NoticeID, r.URL.RequestURI()))
	})
}

func termsNoticePromptURL(id, next string) string {
	return termsnotice.PathPage + "?prompt=1&id=" + url.QueryEscape(id) + "&next=" + url.QueryEscape(next)
}

// termsNoticeAfterSignIn is where user goes after signing in: dest, or the
// notice page (which then goes on to dest) when termsnotice.Due wants it
// opened now. Only for a holder of the settings grant, only with an empty
// basket and no pending tender, never in the demo and never on a self-order
// kiosk. A failed read keeps dest: signing in never depends on a notice.
func termsNoticeAfterSignIn(ctx context.Context, d *common.Deps, svc *auth.Service, user auth.User, dest string) string {
	if !termsnotice.Waiting() {
		return dest
	}
	if mode, _, err := d.Settings.Get(ctx, "display.mode"); err != nil || mode == "self_order" {
		return dest
	}
	if done, _, err := d.Settings.Get(ctx, "setup.completed"); err != nil || done != "true" {
		return dest
	}
	manager, err := svc.Can(ctx, user, "settings")
	if err != nil || !manager {
		return dest
	}
	if mustChooseTerms(ctx, d) { // dest leads to the opening page (terms_opening.go)
		return dest
	}
	ns, st := loadTermsNotices(ctx, d)
	dec := termsnotice.Due(ns, st, termsNoticeNow(), termsnotice.Flags{
		Manager: true, Demo: d.Cfg != nil && d.Cfg.Demo, Busy: termsNoticeBusy(d),
	})
	if !dec.Prompt {
		return dest
	}
	return termsNoticePromptURL(dec.NoticeID, dest)
}
