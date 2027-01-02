package pages

import (
	"net/http"
	"os"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
)

// The signing setup pages (Fiscal / TSE provider, Connect) are for a signed-in
// admin only (owner decision 2027-01-02). That admin chooses the provider, saves
// a test connection and tests it without typing a PIN. What stops signing or
// touches a live connection still asks for the owner PIN each time.

func isAdminRole(role string) bool { return role == "admin" || role == "super_admin" }

// signedInAdmin returns the id of the admin signed in on this request. With
// sign-in switched off, or nobody signed in, there is none.
func signedInAdmin(r *http.Request) (id string, ok bool) {
	if auth.Disabled(os.Getenv("UT_AUTH")) {
		return "", false
	}
	u, signedIn := auth.FromContext(r.Context())
	if !signedIn || !isAdminRole(u.Role) {
		return "", false
	}
	return u.ID, true
}

// requireSetupAdmin refuses a signed-in person who is not an admin and tells
// them that an admin must sign in. By role, not by permission: a custom grant
// does not open these pages. Without a person it leaves the decision to the
// caller's own permission check.
func requireSetupAdmin(w http.ResponseWriter, r *http.Request) bool {
	_, signedIn := auth.FromContext(r.Context())
	if _, admin := signedInAdmin(r); admin || !signedIn || auth.Disabled(os.Getenv("UT_AUTH")) {
		return true
	}
	if r.Method == http.MethodGet && httpx.IsFragmentSwap(w, r) && !isAdminEmbed(r) {
		// htmx drops the body of a 403: open the page itself, which says why.
		w.Header().Set("HX-Redirect", r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	httpx.RenderError(w, r, http.StatusForbidden, "settings.fiscal_provider.admin_sign_in", nil)
	return false
}
