package pages

import (
	"errors"
	"net/http"
	"os"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// elevationOutcome is checkOrElevate's verdict for a single request.
type elevationOutcome int

const (
	// allowed: the session user can already perform the action — proceed
	// exactly as before, actor = the session user.
	allowed elevationOutcome = iota
	// elevated: the session user could NOT perform the action, but a valid
	// approver PIN was supplied and the approver CAN — proceed as the
	// approver, and record the originally-blocked session user alongside
	// it (InsertAuditElevated).
	elevated
	// needsElevation: the session user cannot perform the action and no
	// usable approver PIN was supplied (or the one supplied failed) —
	// render the elevation prompt instead of a flat 403.
	needsElevation
)

// errApproverInsufficientRole is checkOrElevate's own Err when a PIN
// authenticates fine (AuthorizeManager's own manager/admin/super_admin role
// floor) but the resulting user's role still isn't granted the specific
// action being gated — e.g. a manager's PIN against a super_admin-only
// action like permission_management. Never wrapped from auth's own
// sentinels since this is a distinct failure mode: the PIN was genuinely
// valid, its OWNER just isn't allowed to approve this particular action.
var errApproverInsufficientRole = errors.New("approver cannot perform this action")

// errAuthServiceUnavailable is checkOrElevate's Err when dp.AuthSvc is nil
// and a PIN was actually supplied (so an auth.Service is genuinely needed to
// verify it). Currently unreachable in production — every real caller wires
// AuthSvc, and canPerform() would itself nil-panic on a nil dp.AuthSvc
// before checkOrElevate ever got this far — but this fails closed rather
// than minting a throwaway auth.Service (which would reset the shared-
// device PIN lockout counter fiscal_api.go/inventory_api.go's own
// precedents rely on being persistent), so a future change to canPerform's
// own nil-handling can't quietly turn "mint a fresh Service" into a live
// footgun.
var errAuthServiceUnavailable = errors.New("auth service unavailable for elevation")

// errStepUpCrossOrigin is checkStepUp's Err when the request is not a
// same-origin call from the till's own page (Sec-Fetch-Site / Origin, see
// sameOriginRequest). Refused before any PIN lookup, so a web page in the
// till's browser can neither approve an action nor probe PINs
// (ut-docs#5156, design-5127 §5 M5).
var errStepUpCrossOrigin = errors.New("step-up request is not same-origin")

// errStepUpSessionNotPermitted is checkStepUp's Err when the SESSION user
// cannot perform action itself (canPerform, grant-based so a custom role
// holding the grant passes — ADR-0128) — only checked when auth is enabled. Refused before any PIN lookup, so a cashier session
// can neither burn the shared PIN lockout nor use step-up endpoints as a PIN
// oracle (ut-docs#5156, design-5127 §5 M5).
var errStepUpSessionNotPermitted = errors.New("session cannot perform step-up for this action")

// elevationCheck is checkOrElevate's verdict, both branches of the
// dual-attribution split (ut-docs#557) carried on one value: which session
// user was gated (ActorID, on any Outcome), and — only once Outcome ==
// elevated — which approver ended up authorizing it (ApproverID). Err is
// set exactly when a PIN WAS supplied but failed (wrong/locked/insufficient
// role), so the caller can render a real error instead of a first-time
// "PIN required" prompt (mirrors fiscal_api.go's own error branching).
type elevationCheck struct {
	Outcome    elevationOutcome
	ActorID    string // current session user (the blocked user, if not allowed)
	ApproverID string // set only when Outcome == elevated
	Err        error  // set when a PIN WAS supplied but failed
	// ProofPIN is the PIN the approver typed, set ONLY by verifyElevationPIN
	// when Outcome == elevated (ut-docs#7905). saveShopSettings forwards it
	// as the operator proof. A pointer to an unexported field: %v/%+v/%#v of
	// the check print an address and JSON prints {}, never the PIN.
	ProofPIN *proofSecret
	// stepUp: the settings step-up leg ran (ut-docs#8095), so a re-prompt
	// uses the proof wording. proofWired: the gate was settingsChangeCheck,
	// so a refused save may open the PIN dialog. No secret in either.
	stepUp, proofWired bool
}

// proofSecret holds a PIN that must never reach a log line, a format verb or
// JSON. Read it only with reveal(); never format the pointer's target itself.
type proofSecret struct{ pin string }

func newProofSecret(pin string) *proofSecret { return &proofSecret{pin: pin} }

// reveal returns the PIN, or "" for none.
func (p *proofSecret) reveal() string {
	if p == nil {
		return ""
	}
	return p.pin
}

// checkOrElevate is the generalized manager-override-elevation gate
// (ut-docs#557): a canPerform()-gated, mutating, audit-writing handler calls
// this in place of a flat `if !canPerform(...) { 403 }`, using the SAME
// action string it already gates on. pin is whatever the request's own
// override_pin field carried (form field or JSON body — the caller decodes
// that, same content-type branching every existing handler already does;
// checkOrElevate itself never touches the request body).
//
// Modeled directly on fiscal_api.go's createSigningOverride (a bespoke,
// pre-#557 manager-PIN-elevation precedent — explicitly out of scope to
// modify, ADR-0052; the inventory negative-stock override that was its
// sibling was removed in ut-docs#3631), generalized to any canPerform() action rather than
// each handler re-implementing its own PIN-lookup-then-role-recheck:
//
//   - canPerform(action) true: no elevation needed at all (allowed).
//   - canPerform false, pin == "": a first-time prompt, not a failed
//     attempt (needsElevation, Err nil).
//   - canPerform false, pin set: AuthorizeManager(pin) — the SAME
//     shared-device-lockout PIN lookup fiscal/inventory already use, so
//     this endpoint is no more of a brute-force oracle than those are.
//     ErrLockedOut/ErrInvalidPIN/any other error all deny (needsElevation,
//     Err set).
//   - AuthorizeManager succeeds: the approver's role passed AuthorizeManager's
//     OWN manager/admin/super_admin floor, but that is NOT the same as "can
//     perform THIS action" — re-checked via svc.Can(ctx, approver, action)
//     directly (not canPerform, which reads the *session* user off the
//     request context, not the approver) exactly like fiscal_api.go
//     re-checks the PIN owner's role before trusting it. A manager's PIN
//     against a super_admin-only action (e.g. permission_management) fails
//     here, not silently succeeds.
//   - svc.Can approves: elevated — ActorID stays the originally-blocked
//     session user (for InsertAuditElevated's blockedActorID), ApproverID
//     is who actually gets to act.
func checkOrElevate(dp *common.Deps, r *http.Request, action, pin string) elevationCheck {
	actorID := getSessionUserID(r)

	if canPerform(dp, r, action) {
		return elevationCheck{Outcome: allowed, ActorID: actorID}
	}
	return verifyElevationPIN(dp, r, actorID, pin, action)
}

// checkOrElevateBound checks the session holds every action, else the
// manager PIN, and the PIN only counts for the
// exact request the prompt summarised (ut-docs#7085). binding is the
// approvalBinding of the values the caller computed from THIS request; the
// returned token (non-empty when Outcome == needsElevation) must be rendered
// in the prompt as the hidden "approval" field. A missing, used, expired,
// other-user or edited approval is refused BEFORE the PIN lookup, so it
// neither ticks the shared lockout nor writes audit/shrinkage rows. A wrong
// PIN re-renders the same token, so retyping works; the token is consumed
// only when the elevated action may proceed.
func checkOrElevateBound(dp *common.Deps, r *http.Request, binding string, actions ...string) (elevationCheck, string) {
	return checkOrElevateApproval(dp, r, binding, r.Form.Get("override_pin"), r.Form.Get("approval"), actions...)
}

// checkOrElevateApproval is the bound gate (ut-docs#7085, #7140): pin and tok
// come from the caller (form fields or a decoded JSON body); everything else
// is checkOrElevateBound's contract.
func checkOrElevateApproval(dp *common.Deps, r *http.Request, binding, pin, tok string, actions ...string) (elevationCheck, string) {
	actorID := getSessionUserID(r)
	all := true
	for _, a := range actions {
		if !canPerform(dp, r, a) {
			all = false
			break
		}
	}
	if all {
		return elevationCheck{Outcome: allowed, ActorID: actorID}, ""
	}
	if pin == "" {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID}, elevationApprovals.mint(actorID, binding)
	}
	if !elevationApprovals.valid(tok, binding) {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: errApprovalStale}, elevationApprovals.mint(actorID, binding)
	}
	check := verifyElevationPIN(dp, r, actorID, pin, actions...)
	if check.Outcome != elevated {
		return check, tok
	}
	if !elevationApprovals.consume(tok, binding) {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: errApprovalStale}, elevationApprovals.mint(actorID, binding)
	}
	return check, ""
}

// checkFreshPINBound always asks for a manager's PIN, also when the session holds
// the action, and the PIN only counts for the exact request the prompt summarised
// (see checkOrElevateBound for binding and the returned token).
func checkFreshPINBound(dp *common.Deps, r *http.Request, binding, action string) (elevationCheck, string) {
	actorID, pin, tok := getSessionUserID(r), r.Form.Get("override_pin"), r.Form.Get("approval")
	ask := func(err error) (elevationCheck, string) {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: err}, elevationApprovals.mint(actorID, binding)
	}
	switch {
	case !sameOriginRequest(r):
		return ask(errStepUpCrossOrigin)
	case pin == "":
		return ask(nil)
	case !elevationApprovals.valid(tok, binding):
		return ask(errApprovalStale)
	}
	check := verifyElevationPIN(dp, r, actorID, pin, action)
	if check.Outcome != elevated {
		return check, tok
	}
	if !elevationApprovals.consume(tok, binding) {
		return ask(errApprovalStale)
	}
	return check, ""
}

// elevationJSONCode maps elevationCheck.Err to the JSON error code of a
// refused elevated JSON request (ut-docs#7140; #7141 reuses it).
func elevationJSONCode(err error) string {
	switch {
	case err == nil:
		return "manager_pin_required"
	case errors.Is(err, errApprovalStale):
		return "approval_changed"
	case errors.Is(err, auth.ErrInvalidPIN):
		return "invalid_pin"
	case errors.Is(err, auth.ErrLockedOut):
		return "locked_out"
	case errors.Is(err, errAuthServiceUnavailable), errors.Is(err, errStepUpCrossOrigin):
		return "elevation_unavailable"
	default: // errApproverInsufficientRole, Can errors
		return "insufficient_role"
	}
}

// writeElevationRefusalJSON writes the refusal of a bound JSON gate: 403 (or
// lockoutStatus when the PIN lockout tripped) with
// {"data":null,"error":{"code","message","approval"}}. The caller re-sends
// the same values plus "approval" and the manager PIN. "approval" is omitted
// only when tok is empty (crypto/rand failure).
func writeElevationRefusalJSON(w http.ResponseWriter, r *http.Request, check elevationCheck, tok string, lockoutStatus int) {
	status := http.StatusForbidden
	if errors.Is(check.Err, auth.ErrLockedOut) {
		status = lockoutStatus
	}
	key := elevationErrorKey(check.Err)
	if key == "" {
		key = "common.error.manager_or_admin_required"
	}
	if errors.Is(check.Err, errApprovalStale) {
		// The prompt's "check what is shown above" means nothing to an API caller.
		key = "elevation.error_approval_changed_api"
	}
	e := map[string]string{
		"code":    elevationJSONCode(check.Err),
		"message": httpx.T(httpx.ResolveLocale(w, r), key),
	}
	if tok != "" {
		e["approval"] = tok
	}
	writeJSON(w, status, map[string]any{"data": nil, "error": e})
}

// checkStepUp is checkOrElevate's step-up sibling (ut-docs#1841, ADR-0087):
// where checkOrElevate answers "can this session do X, and if not, can a
// PIN get it past that denial", checkStepUp always demands a fresh PIN —
// it NEVER short-circuits to allowed just because canPerform(action) is
// already true for the session. actorID is always the session user
// (getSessionUserID); Outcome is elevated only once a real approver PIN
// verified, exactly like checkOrElevate's own PIN path (same
// AuthorizeManager/Can sequence, same lockout sharing, same error
// mapping).
//
// Gates, in order, each refusing with needsElevation + a sentinel Err and
// BEFORE any PIN lookup (ut-docs#5156, design-5127 §5 M5), so every caller —
// the Settings → Data handlers, backup restore, the cloud-move approval —
// gets them structurally:
//
//  1. sameOriginRequest: Sec-Fetch-Site/Origin must not be cross-origin
//     (errStepUpCrossOrigin).
//  2. dp.AuthSvc must exist (errAuthServiceUnavailable, fail closed).
//  3. Unless auth is disabled (UT_AUTH=off), the SESSION user must hold
//     action itself (canPerform: by grant, never by role name, so a custom
//     role with the grant passes — ADR-0128) — the PIN alone is not enough
//     (errStepUpSessionNotPermitted). AuthorizeManager is not called
//     for a refused session, so it cannot burn the device-wide lockout.
//
// Use checkStepUp when the action is irreversible (or destroys/moves real
// data) and the UI that reaches the handler is ALREADY manager-only — e.g.
// a {{ if .isManager }} block whose buttons ALSO canPerform-gate the
// handler itself. In that shape every session reaching the handler is
// exactly the session checkOrElevate would wave through with no PIN at
// all, which would be strictly WEAKER than whatever confirmation existed
// before (see data_api.go's four Settings → Data handlers: catalog
// cleanup, reset transaction history, archive purge, archive restore —
// the case this was built for). Use checkOrElevate everywhere else: its
// whole point is to let a session that CAN'T normally perform an action
// recover via a manager's PIN instead of a flat 403 — checkStepUp has no
// such recovery role, it only re-proves authority someone already holds.
func checkStepUp(dp *common.Deps, r *http.Request, action, pin string) elevationCheck {
	actorID := getSessionUserID(r)
	refuse := func(err error) elevationCheck {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: err}
	}

	if !sameOriginRequest(r) {
		return refuse(errStepUpCrossOrigin)
	}
	if dp.AuthSvc == nil {
		return refuse(errAuthServiceUnavailable)
	}
	if !auth.Disabled(os.Getenv("UT_AUTH")) {
		if _, ok := auth.FromContext(r.Context()); !ok || !canPerform(dp, r, action) {
			return refuse(errStepUpSessionNotPermitted)
		}
	}
	return verifyElevationPIN(dp, r, actorID, pin, action)
}

// verifyElevationPIN is the PIN-verification leg checkOrElevate and
// checkStepUp both run once they've decided a PIN check is actually
// needed — factored out so the two never duplicate (and risk drifting)
// the AuthorizeManager/Can sequence, the lockout-sharing behaviour, or the
// error-to-Outcome mapping. Never called directly by a handler.
func verifyElevationPIN(dp *common.Deps, r *http.Request, actorID, pin string, actions ...string) elevationCheck {
	if pin == "" {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID}
	}

	svc := dp.AuthSvc
	if svc == nil {
		// Fail closed rather than silently minting a fresh auth.Service
		// (see errAuthServiceUnavailable's doc comment) — deny instead of
		// risking a lockout-counter reset if this ever becomes reachable.
		return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: errAuthServiceUnavailable}
	}

	// Shares the login lockout (checkPIN), so this is no more of a
	// brute-force oracle than the manager-PIN gates it generalizes.
	approver, err := svc.AuthorizeManager(r.Context(), pin)
	if err != nil {
		return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: err}
	}

	// AuthorizeManager only confirmed "some manager/admin/super_admin PIN" —
	// re-check the APPROVER (not the session user canPerform would read)
	// actually holds EVERY gated action, exactly as fiscal_api.go re-checks
	// the PIN owner's role before trusting it.
	for _, action := range actions {
		can, err := svc.Can(r.Context(), approver, action)
		if err != nil {
			return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: err}
		}
		if !can {
			return elevationCheck{Outcome: needsElevation, ActorID: actorID, Err: errApproverInsufficientRole}
		}
	}

	return elevationCheck{Outcome: elevated, ActorID: actorID, ApproverID: approver.ID, ProofPIN: newProofSecret(pin)}
}

// elevationErrorKey maps checkOrElevate's Err into an i18n key for the
// elevation prompt's inline error span — nil (no attempt yet / first-time
// prompt) renders no error at all.
func elevationErrorKey(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, auth.ErrLockedOut):
		return "elevation.error_locked_out"
	case errors.Is(err, auth.ErrInvalidPIN):
		return "elevation.error_invalid_pin"
	case errors.Is(err, errApprovalStale):
		return "elevation.error_approval_changed"
	case errors.Is(err, errAuthServiceUnavailable), errors.Is(err, errStepUpCrossOrigin):
		return "elevation.error_unavailable"
	case errors.Is(err, errStepUpSessionNotPermitted):
		// The session, not the PIN, is what lacks the right: say so with
		// the same message requirePage shows (no new key).
		return "common.error.manager_or_admin_required"
	default: // errApproverInsufficientRole, or any other AuthorizeManager/Can failure
		return "elevation.error_insufficient_role"
	}
}

// elevationHiddenField mirrors one field of the original triggering form —
// the elevation dialog's own form re-POSTs to the SAME URL/method as the
// original action, so anything besides override_pin the handler needs must
// round-trip through here.
type elevationHiddenField struct{ Name, Value string }

// renderElevationPrompt writes the elevation dialog fragment (web/ui/
// partials/elevation_prompt.html) as the response — status 200. The
// response body carries two independently-swapped pieces (see that
// template's own doc comment): a small hint that lands in hxTarget (the
// SAME target the triggering element already uses, so a denial still
// renders something in place instead of a flat 403), and the dialog itself,
// out-of-band-swapped into the page's own top-level #elevation-modal
// placeholder (web/ui/layouts/base.html) rather than nested inside hxTarget
// — hxTarget is still passed through as the DIALOG's own retry target
// (postAction is the original handler's own URL; the dialog's form re-POSTs
// there, and its response — success OR another prompt — must land back in
// hxTarget exactly as the original request would have). hidden replays
// whatever else that form needs beyond override_pin. summary is a
// human-readable, pre-translated description of the specific action being
// approved (Fix for ut-docs#557's "approver can't see what they're
// approving" finding) — empty renders no summary line.
func renderElevationPrompt(w http.ResponseWriter, r *http.Request, postAction, hxTarget, summary string, hidden []elevationHiddenField, check elevationCheck) {
	renderElevationPromptMode(w, r, postAction, hxTarget, summary, hidden, check, false)
}

// renderElevationPromptMode is renderElevationPrompt with proof=true for the
// users-page step-up (ut-docs#7902): the same dialog with "your PIN" wording
// (users.proof.*) instead of the manager-approval wording.
func renderElevationPromptMode(w http.ResponseWriter, r *http.Request, postAction, hxTarget, summary string, hidden []elevationHiddenField, check elevationCheck, proof bool) {
	renderElevationPromptCtx(w, r, postAction, hxTarget, summary, hidden, check, proof, "", "")
}

// renderElevationPromptCtx is renderElevationPromptMode plus an optional
// context line (ctxName in <bdi>, then ctxNote) shown inside the dialog, so
// the approver sees WHAT is approved while the dialog covers the page (Connect
// a plugin setup shows the account name and last 4). Empty = no line.
func renderElevationPromptCtx(w http.ResponseWriter, r *http.Request, postAction, hxTarget, summary string, hidden []elevationHiddenField, check elevationCheck, proof bool, ctxName, ctxNote string) {
	// Explicit rather than relying on Go's automatic content-sniffing (which
	// would land on the same value anyway, since the template's first bytes
	// are HTML): ut-docs#794's two non-htmx, raw-fetch callers
	// (POST /api/reports/eod/range, POST /api/reports/archive/export — see
	// app.js's postWithElevation) have no htmx runtime doing OOB-swap
	// detection for them, so they distinguish "this response is the
	// elevation prompt" from "this response is a real error" (http.Error's
	// text/plain) purely by this header. Every htmx-driven site is
	// unaffected either way.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// X-UT-Response: elevation-prompt (ut-docs#795 review Blocker 1) — a
	// SECOND, explicit signal alongside Content-Type above, for htmx-driven
	// callers whose own success/refusal responses ALSO carry
	// Content-Type: text/html (so Content-Type alone can't tell "prompt"
	// apart from "done" the way settings.html's report-retention form does —
	// that form's real success is a bare 204 with no Content-Type at all,
	// but users_page.go's usersRespondOK/usersRespondError both render a
	// real HTML body on every branch, colliding with this header's own
	// text/html value). Harmless to every OTHER checkOrElevate site: they
	// simply never look at it and keep using the Content-Type check. See
	// users_page.go's usersRespondOK/usersRespondError for the "ok"/"refused"
	// counterparts, and users.html / elevation_prompt.html for the client
	// side that reads all three.
	w.Header().Set("X-UT-Response", "elevation-prompt")
	// ut-docs#8095 (UX M2): the settings step-up shows no summary line, in
	// the first prompt and in a wrong-PIN re-prompt alike.
	if check.stepUp {
		summary = ""
	}
	httpx.RenderPartial("ui/partials/elevation_prompt.html", map[string]any{
		"Action":   postAction,
		"HxTarget": hxTarget,
		"Hidden":   hidden,
		"Summary":  summary,
		"ErrKey":   elevationErrorKey(check.Err),
		"Proof":    proof || check.stepUp,
		"CtxName":  ctxName,
		"CtxNote":  ctxNote,
	})(w, r)
}
