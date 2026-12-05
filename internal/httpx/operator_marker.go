package httpx

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/auth"
)

// operatorAnon is the marker of a request with no signed-in session: a
// signed-out page, or a till running with UT_AUTH=off (which never has one).
const operatorAnon = "anon"

// OperatorMarker is an opaque, non-PII token for "who is signed in on this
// page" (ut-docs#7831): the one-way session key, never the cookie or a user
// id. base.html renders it as <body data-ut-operator>; the bug-report draft
// (web/public/bugreport-draft.js) is bound to it, so a logout, an operator
// switch or an expired session starts the next operator on an empty panel.
func OperatorMarker(r *http.Request) string {
	if r == nil {
		return operatorAnon
	}
	if k := auth.SessionKey(r.Context()); k != "" {
		return k
	}
	return operatorAnon
}
