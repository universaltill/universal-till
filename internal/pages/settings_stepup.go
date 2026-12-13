package pages

import (
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode"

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
		// The main till checks the prover against "settings" (pos-auth.md), so
		// verify that locally even when this handler's gate action is another
		// one (eod_report): a PIN owner without "settings" is refused here, not
		// after the round trip.
		elev = checkStepUp(d, r, "settings", pin)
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

// settingsSecretWords are whole words that mark a form field as possibly
// holding a secret; a form with one never has its fields written back into
// the dialog's HTML. The field name is split into words on `_`, `-`, `.`,
// other non-alphanumerics and camelCase (drawerPin -> drawer, pin), then each
// word is compared whole: "shipping"/"mapping" do not hit "pin". The word
// "key" alone is not secret (the all-settings form has a field named exactly
// `key` holding a setting's name), but "key" next to another word is
// (api_key, secret_key, apiKey).
var settingsSecretWords = map[string]bool{
	"pass": true, "password": true, "passwd": true, "passcode": true, "pwd": true,
	"secret": true, "secrets": true, "token": true, "tokens": true,
	"pin": true, "credential": true, "credentials": true,
	"cvv": true, "cvc": true, "card": true,
	"code": true, "otp": true, "iban": true,
}

// settingsFieldWords splits a form field name into lower-case words.
func settingsFieldWords(name string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(name)
	for i, c := range rs {
		switch {
		case unicode.IsLetter(c) || unicode.IsDigit(c):
			if unicode.IsUpper(c) && i > 0 && unicode.IsLower(rs[i-1]) {
				flush()
			}
			cur = append(cur, c)
		default:
			flush()
		}
	}
	flush()
	return words
}

func settingsSecretField(name string) bool {
	words := settingsFieldWords(name)
	for _, w := range words {
		if settingsSecretWords[w] || (w == "key" && len(words) > 1) {
			return true
		}
	}
	return false
}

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
		if settingsSecretField(name) {
			return false
		}
		for _, v := range vals {
			hidden = append(hidden, elevationHiddenField{Name: name, Value: v})
		}
	}
	sortHidden(hidden)
	// The retry posts to the path only, dropping any query string: safe today because no
	// wired shop-scope save reads one (the plugin options ?scope=register route is unwired).
	renderElevationPromptMode(w, r, r.URL.Path, "#"+target, "", hidden, elevationCheck{}, true)
	return true
}

// sortHidden orders the echoed fields by name only; sort.SliceStable keeps
// each name's values in the order the form sent them.
func sortHidden(h []elevationHiddenField) {
	sort.SliceStable(h, func(i, j int) bool { return h[i].Name < h[j].Name })
}
