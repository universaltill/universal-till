package pages

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8095 (ADR-0115 §1, ADR-0087), the Settings twin of #7902
// (user_sync_stepup.go): on an additional till whose main till requires the
// operator's PIN (settings.apply_elevation_required), a session that may
// already change settings has no PIN to send. The main till answers
// operator_proof_required; the respond helpers then open the in-place PIN
// dialog (proof wording), this till verifies the typed PIN locally with
// checkStepUp, and only then forwards it as actor_pin over pinned TLS. The
// PIN is never stored, logged, audited or echoed into a hidden field.

// settingsChangeCheck is checkOrElevate plus the step-up leg: on a till that
// follows a main till, a session-allowed request that carries an
// override_pin is a step-up retry, so the PIN is verified with checkStepUp
// (same-origin, session still holds the action, PIN of a user who holds it,
// shared sign-in lockout). The PIN's owner becomes the approver. action must
// be a string literal at the call site so the permission-page guard sees it.
// It only ever makes the check stricter. Every handler that saves through the
// main till gates with this (TestSettingsSavePathsUseStepUp_8095).
func settingsChangeCheck(d *common.Deps, r *http.Request, action, pin string) elevationCheck {
	elev := checkOrElevate(d, r, action, pin)
	if elev.Outcome == allowed && pin != "" && tillFollowsMain(r.Context(), d) {
		elev = checkStepUp(d, r, action, pin)
		elev.stepUp = true
	}
	elev.proofWired = true
	return elev
}

// settingsPromptTarget is the htmx target the PIN dialog may swap its answer
// into: a message span (id ends in -msg), which every Settings card swaps
// with innerHTML. Any other target (outerHTML, beforeend, closest ...) would
// take the retry's fragment wrongly, so it gets the plain message instead.
var settingsPromptTarget = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,58}-msg$`)

// settingsSecretField matches a form field that may hold a secret; a form
// with one never has its fields written back into the dialog's HTML.
var settingsSecretField = regexp.MustCompile(`(?i)pass|secret|token|key|pwd|pin|credential|cvv|card`)

// settingsProofPrompt renders the PIN dialog for a promptable refusal and
// reports whether it did. It prompts only for an htmx form post to a
// message-span target, with no PIN yet and no secret-like field; everything
// else (fetch/JSON, multipart, full-page posts, a PIN that was sent and
// still refused) keeps the plain message.
func settingsProofPrompt(w http.ResponseWriter, r *http.Request, se *errSettingsSync) bool {
	if se == nil || !se.promptable || r.Header.Get("HX-Request") != "true" {
		return false
	}
	target := r.Header.Get("HX-Target")
	if !settingsPromptTarget.MatchString(target) {
		return false
	}
	if ct := strings.ToLower(r.Header.Get("Content-Type")); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		return false
	}
	if r.PostForm == nil {
		_ = r.ParseForm()
	}
	if r.PostForm.Get("override_pin") != "" {
		return false
	}
	var hidden []elevationHiddenField
	for name, vals := range r.PostForm {
		if name == "override_pin" || name == "approval" {
			continue
		}
		if settingsSecretField.MatchString(name) {
			return false
		}
		for _, v := range vals {
			hidden = append(hidden, elevationHiddenField{Name: name, Value: v})
		}
	}
	sortHidden(hidden)
	renderElevationPromptMode(w, r, r.URL.Path, "#"+target, "", hidden, elevationCheck{}, true)
	return true
}

func sortHidden(h []elevationHiddenField) {
	for i := 1; i < len(h); i++ {
		for j := i; j > 0 && (h[j].Name < h[j-1].Name || (h[j].Name == h[j-1].Name && h[j].Value < h[j-1].Value)); j-- {
			h[j], h[j-1] = h[j-1], h[j]
		}
	}
}
