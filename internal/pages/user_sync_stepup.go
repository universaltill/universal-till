package pages

import (
	"errors"
	"net/http"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7902 (ADR-0115 §1, ADR-0087): on an additional till whose main
// till requires the operator's PIN (users.apply_elevation_required), a
// session that may already make a users change has no PIN to send. The main
// till answers operator_proof_required; this till then shows the in-place PIN
// dialog (proof wording), verifies the typed PIN locally with checkStepUp and
// only then forwards it as actor_pin. The PIN is never stored, logged,
// audited or echoed into a hidden field.

// userChangeCheck is checkOrElevate("user_management") plus the step-up leg: on
// a till that follows a main till, a session-allowed request that carries an
// override_pin is a step-up retry, so the PIN is verified with checkStepUp
// (same-origin, session still holds the action, PIN of a user who holds it).
// The step-up action is permission_management when the change creates, grants
// or removes super_admin (touchesSuper), else user_management; both are string
// literals so the permission page guard sees them. The bool is true when the
// step-up leg ran. It only ever makes the check stricter.
func userChangeCheck(d *common.Deps, r *http.Request, pin string, touchesSuper bool) (elevationCheck, bool) {
	elev := checkOrElevate(d, r, "user_management", pin)
	if elev.Outcome == allowed && pin != "" && tillFollowsMain(r.Context(), d) {
		if touchesSuper {
			return checkStepUp(d, r, "permission_management", pin), true
		}
		return checkStepUp(d, r, "user_management", pin), true
	}
	return elev, false
}

// userSyncNeedsProof reports that the main till asked for a PIN this request
// did not carry: the request was session-allowed (no PIN sent) and the main
// till answered operator_proof_required.
func userSyncNeedsProof(err error, elev elevationCheck) bool {
	var se *errUserSync
	return elev.Outcome == allowed && errors.As(err, &se) && se.Code == "operator_proof_required"
}

// renderUserProofPrompt renders the shared PIN dialog in proof ("your PIN")
// wording; the form re-POSTs to postAction with override_pin.
func renderUserProofPrompt(w http.ResponseWriter, r *http.Request, postAction, hxTarget, summary string, hidden []elevationHiddenField, elev elevationCheck) {
	renderElevationPromptMode(w, r, postAction, hxTarget, summary, hidden, elev, true)
}

// renderUserPrompt picks the proof wording for a step-up retry and the
// manager-override wording otherwise.
func renderUserPrompt(w http.ResponseWriter, r *http.Request, proof bool, postAction, hxTarget, summary string, hidden []elevationHiddenField, elev elevationCheck) {
	renderElevationPromptMode(w, r, postAction, hxTarget, summary, hidden, elev, proof)
}
