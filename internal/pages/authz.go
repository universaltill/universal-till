package pages

import (
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// canPerform reports whether the current request's operator is granted
// action, per d.AuthSvc.Can() and the #554 role_permissions catalog. This
// replaced the blanket isManagerOrAuthOff gate one subsystem at a time
// (#555, split across 5 successor cards so each diff stayed reviewable) —
// isManagerOrAuthOff had zero remaining call sites once the last successor
// (#713) merged, and was removed (#721).
//
// Same UT_AUTH=off escape hatch the old gate had: with auth disabled
// there is no session to check, so dev/CI tooling passes. Fails closed
// otherwise — no session, an unknown user/action pairing, or a DB error all
// deny, matching AuthRepo.HasPermission's own closed-permission model.
//
// Note: Can() also grants the super_admin role, while the old gate/
// User.IsManager() only recognized manager/admin — a real broadening
// versus the gate it replaced. This USED to be inert for every existing
// till, since no code path could create a super_admin-role user (see
// #555's tracking comment) — no longer true since ut-docs#761 added the
// promotion path, which is exactly why IsManager() itself was updated in
// that same change to also recognize super_admin (auth/service.go):
// otherwise promoting an operator to the highest role would have silently
// stripped them of every IsManager()-gated page.
func canPerform(d *common.Deps, r *http.Request, action string) bool {
	if auth.Disabled(os.Getenv("UT_AUTH")) {
		return true
	}
	u, ok := auth.FromContext(r.Context())
	if !ok {
		return false
	}
	can, err := d.AuthSvc.Can(r.Context(), u, action)
	if err != nil {
		return false
	}
	return can
}

// requirePage is the page-level gate (ut-docs#3079, cashier is sale-only):
// when the operator lacks action it renders the same 403 error page
// audit_page.go does — base.html with the rail intact, so a cashier who
// typed the URL still has Sell — and returns false; the caller returns.
// For an htmx fragment route the 403 is not swapped (htmx leaves 4xx
// unswapped) and base.html's generic #pos-alert surface reports it.
func requirePage(d *common.Deps, w http.ResponseWriter, r *http.Request, action string) bool {
	if canPerform(d, r, action) {
		return true
	}
	httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
	return false
}

// sameOriginRequest reports whether r looks like a same-origin call from the
// till's own page: Sec-Fetch-Site absent or "same-origin", and Origin absent
// or an http(s) URL whose host equals r.Host (case-insensitive). Missing
// headers (old clients, non-browser callers) are allowed — a forged request
// from a web page always carries them. Shared by the cloud-pair wizard guard
// and checkStepUp (ut-docs#5156) so the two cannot drift.
func sameOriginRequest(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

// ownPagePost lets a form pass that was sent from the till's own pages
// (sameOriginRequest); for any other it renders the refusal.
func ownPagePost(w http.ResponseWriter, r *http.Request) bool {
	if sameOriginRequest(r) {
		return true
	}
	httpx.RenderError(w, r, http.StatusForbidden, "settings.fiscal_unsigned.error.cross_origin", nil)
	return false
}
