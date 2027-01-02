package pages

// The opening page of a till whose shop uses our cloud service without an
// acceptance on record (ADR-0289; owner, 31 December 2026: "put the term for sign
// at the oppening page of the till and they have to sign it"; approved by the Legal
// role as a forced choice): "Accept" or "Use the till without the cloud". A manager
// who may not decide for the business says so and goes on; the page returns at
// the next opening and the named day stays.
//
//   - a manager gets it at every opening (start, sign-in, after an update)
//     until one of them answered: a small window that lies over every page of
//     the till and closes only with one of its three buttons (owner, 2 January
//     2027, ut-docs#9081). A cashier reads one line on the sale screen and sells on;
//   - only the cloud asks, and only a shop that uses the cloud service (its
//     switch off = nothing is asked). A shop on an earlier version has the
//     notice with its 30 days (terms_notice.go);
//   - an open sale is finished first, then the window comes; customer pages are
//     not touched, and the calls behind a page are never stopped;
//   - it stops no sale: the till sells before and after the named day. The
//     cloud alone stops its service for the shop;
//   - a read or a write that fails lets the till open: logged, asked at the next
//     opening.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

const (
	termsSignPath          = termsnotice.PathChoice
	termsSignPathAccept    = "/api/terms-sign"
	termsSignPathDecline   = "/api/terms-sign/without-cloud"
	termsSignPathUndecided = "/api/terms-sign/may-not-decide"

	// The two answers of the setup wizard's terms step (field terms_answer).
	termsAnswerAccept  = "accept"
	termsAnswerWithout = "without"

	maxSignedName = 80

	// What a refused press says; the wizard goes back to its terms step.
	msgTermsTickRequired = "terms.accept.tick_required"
	msgTermsNameRequired = "terms.sign.name_required"
	msgTermsChanged      = "settings.enrol.terms.changed"
)

// withoutTextKey is what the second answer means: "at once" only when the cloud
// says that it stops by itself, else the sentence that is true both ways.
func withoutTextKey(stopOn bool) string {
	if stopOn {
		return "terms.sign.without_text_now"
	}
	return "terms.sign.without_text"
}

// termsSignTextKeys are all texts of the window, in sight or behind a question;
// their English form is what choiceTextHash names in the record.
func termsSignTextKeys(n termsnotice.Notice) []string {
	head := []string{"terms.sign.title", "terms.sign.by_day", "terms.sign.more_nobody", "terms.sign.after_day"}
	if n.Locked {
		head = []string{"terms.sign.locked_title", "terms.sign.locked_text"}
	}
	return append(head,
		"terms.sign.more_why", "terms.sign.why", "terms.sign.who", "terms.sign.accept_lead",
		"terms.accept.merchant_terms", "terms.accept.dpa", "terms.sign.qr",
		"terms.sign.more_without", "terms.sign.without_lead", withoutTextKey(n.StopOn), "terms.sign.export", "terms.sign.questions",
		"terms.sign.name", "terms.sign.name_hint",
		"terms.accept.authority", "terms.accept.confirm", "terms.sign.without", "terms.sign.undecided", "terms.sign.go_on",
	)
}

func choiceTextHash(n termsnotice.Notice) string {
	var b strings.Builder
	for _, k := range termsSignTextKeys(n) {
		b.WriteString(httpx.T("en", k) + "\x00")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// setupTermsAsk is the question of the setup wizard, as this build asks it.
func setupTermsAsk(locale string) termsnotice.Notice {
	return termsnotice.Notice{
		ID: termsnotice.AcceptVersion, Document: termsnotice.DocMerchantTerms, Version: enroll.TermsVersion, Kind: termsnotice.KindAcceptance,
		URL: enroll.TermsURL(locale), AcceptRequired: true, DPAVersion: enroll.DPAVersion, DPAURL: enroll.DPAURL(locale, false), Build: true,
	}
}

// termsToChoose is openTermsAsk with its failures: the gate logs one and lets
// the till open.
func termsToChoose(ctx context.Context, d *common.Deps) (n termsnotice.Notice, ok bool, err error) {
	if d == nil || d.Settings == nil || (d.Cfg != nil && d.Cfg.Demo) {
		return n, false, nil
	}
	for _, key := range []string{termsnotice.KeyPulled, termsnotice.KeyState} {
		if _, _, err := d.Settings.Get(ctx, key); err != nil {
			return n, false, err
		}
	}
	n, ok = openTermsAsk(ctx, d)
	return n, ok, nil
}

// mustChooseTerms: the opening page has a question. A failed read is a no.
func mustChooseTerms(ctx context.Context, d *common.Deps) bool {
	_, ok, err := termsToChoose(ctx, d)
	return ok && err == nil
}

// cashierTermsLine: the sale screen tells a person who may not answer that a
// manager has to.
func cashierTermsLine(r *http.Request, d *common.Deps) bool {
	return termsnotice.Waiting() && !canPerform(d, r, "settings") && !inSelfOrderMode(r.Context(), d) && mustChooseTerms(r.Context(), d)
}

// termsOpeningExempt lists the only pages a manager opens unanswered: signing in
// and out, first setup, the manual and support, customer and kitchen screens,
// and files. Everything else waits for an answer, also an address typed by hand.
// Calls behind a page (a payment, a fiscal signature, power, status) are no
// page navigation (isPageNavigation) and are never stopped.
var termsOpeningExempt = map[string]bool{
	"/login": true, "/pin": true, "/lock": true, "/logout": true, "/setup": true, "/healthz": true, "/version": true,
	"/csp-report": true, "/favicon.ico": true, "/help": true, "/report-issue": true, "/self-order": true, termsSignPath: true,
}

var termsOpeningExemptPrefixes = []string{
	"/setup/", "/help/", "/self-order/", "/kitchen-display/", "/public/", "/themes/", "/plugin-icons/", "/plugin-fonts/",
}

func isTermsOpeningExempt(path string) bool {
	if termsOpeningExempt[path] {
		return true
	}
	for _, p := range termsOpeningExemptPrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// termsOpening remembers, for this run of the till, whose opening is over.
type termsOpening struct {
	d      *common.Deps
	passed *promptedSessions
}

// openingKey is the session; one key for a till without sign-in. ok is false
// for a request nobody signed in for: that is the sign-in's.
func openingKey(r *http.Request) (key string, ok bool) {
	if auth.Disabled(os.Getenv("UT_AUTH")) {
		return "no sign-in", true
	}
	u, ok := auth.FromContext(r.Context())
	if !ok {
		return "", false
	}
	return sessionKey(r, u), true
}

// saleRunning reports whether this register is in the middle of something: it
// is never interrupted. A guest's or the kiosk's order is not this register's.
func saleRunning(d *common.Deps) bool {
	return shiftCloseInFlight.Load() > 0 || cardreaders.SharedInFlight().Len() > 0 || devicepay.CollectActive() || d.Engine != nil &&
		(d.Engine.HasItemsOrByHand() || d.Engine.BasketEditActive() || d.Engine.TenderInFlight() || d.Engine.HasPendingTender())
}

// asks reports whether the person behind r has to answer before page opens.
// Nothing to ask, or a failed read, ends this opening; an open sale only puts
// it off.
func (o *termsOpening) asks(r *http.Request, page string) bool {
	if isTermsOpeningExempt(page) {
		return false
	}
	key, ok := openingKey(r)
	if !ok || o.passed.has(key) {
		return false
	}
	ctx := r.Context()
	noSignIn := auth.Disabled(os.Getenv("UT_AUTH"))
	// Customers never see it: "/" of a self-order till is theirs, and so is
	// every page of one without sign-in.
	if inSelfOrderMode(ctx, o.d) && (page == "/" || noSignIn) {
		return false
	}
	if done, _, err := o.d.Settings.Get(ctx, "setup.completed"); err == nil && done != "true" {
		return false
	}
	if !canPerform(o.d, r, "settings") {
		return false
	}
	_, ask, err := termsToChoose(ctx, o.d)
	if err != nil {
		logging.L().Errorf("terms: not asked at this opening, the record could not be read: %v", err)
	}
	if err != nil || !ask {
		o.passed.add(key)
		return false
	}
	return !saleRunning(o.d)
}

// The status bar of every open page polls termsPollPath. Its answer carries one
// of these events: the question waits for this page (app.js), it was answered,
// or this opening is over (terms-sign.js, for a second browser window).
const (
	termsPollPath     = "/ui/main-till-status"
	termsEventAsk     = "ut:terms-ask"
	termsEventDone    = "ut:terms-answered"
	termsEventPassed  = "ut:terms-passed"
	termsNavHash      = "X-UT-Nav-Hash" // app.js: the place on the page that a link names
	termsSignedTarget = "#terms-sign-window"
)

func (o *termsOpening) pollEvent(r *http.Request) string {
	cur, err := url.Parse(r.Header.Get("HX-Current-URL"))
	if err != nil || cur.Path == "" {
		return ""
	}
	if cur.Path != termsSignPath {
		if o.asks(r, cur.Path) {
			return termsEventAsk
		}
		return ""
	}
	key, ok := openingKey(r)
	if !ok {
		return ""
	}
	if _, ask, err := termsToChoose(r.Context(), o.d); err == nil && !ask {
		return termsEventDone
	}
	if o.passed.has(key) {
		return termsEventPassed
	}
	return ""
}

var navHashRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func (o *termsOpening) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == termsPollPath && r.Header.Get("HX-Request") == "true" {
			if ev := o.pollEvent(r); ev != "" {
				w.Header().Set("HX-Trigger", ev)
			}
		}
		if isPageNavigation(r) {
			switch {
			case r.URL.Path == termsSignPath && httpx.IsBoosted(r): // a page of its own, never a swap
				nameShopRedirect(w, r, r.URL.RequestURI())
				return
			case o.asks(r, r.URL.Path):
				dest := r.URL.RequestURI()
				if hash := r.Header.Get(termsNavHash); navHashRe.MatchString(hash) {
					dest += "#" + hash
				}
				nameShopRedirect(w, r, termsSignURL(dest))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func termsSignURL(next string) string {
	return termsSignPath + "?next=" + url.QueryEscape(next)
}

// safeSignNext is where the till goes on to: the page that was asked for, else
// the sale screen.
func safeSignNext(raw string) string {
	next := safeNoticeReadNext(raw)
	if path, _, _ := strings.Cut(strings.ReplaceAll(next, "#", "?"), "?"); next == noticeReadDefaultNext || path == termsSignPath || path == termsnotice.PathPage {
		return "/"
	}
	return next
}

// signedName checks the typed name of the person who signs.
func signedName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	return name, name != "" && utf8.ValidString(name) && utf8.RuneCountInString(name) <= maxSignedName && strings.IndexFunc(name, unicode.IsControl) < 0
}

// termsSignFields are the texts, codes and versions of the page and of the
// wizard's step.
func termsSignFields(n termsnotice.Notice) map[string]any {
	return map[string]any{
		"version": n.Version, "dpaVersion": n.DPAVersion, "nameMax": maxSignedName,
		"termsURL": n.URL, "termsHref": termsAskHref(n.URL), "termsQR": template.URL(qrDataURI(n.URL, 180)),
		"dpaURL": n.DPAURL, "dpaHref": termsAskHref(n.DPAURL), "dpaQR": template.URL(qrDataURI(n.DPAURL, 180)),
	}
}

// storeSignedTerms records the acceptance: what a registration and Settings
// use, the name, and the record the cloud sync sends. Nothing here needs a
// connection.
func storeSignedTerms(ctx context.Context, d *common.Deps, elev elevationCheck, n termsnotice.Notice, role, locale, name string) (first bool, err error) {
	if err := d.Settings.Set(ctx, enroll.KeyTermsSignedName, name); err != nil {
		return false, err
	}
	if err := enroll.RecordTermsAcceptanceOf(ctx, d.Settings, locale, n.DPAVersion); err != nil {
		return false, err
	}
	return acceptTermsAsk(ctx, d, elev, n, role, locale, true)
}

// signedAlready: this press repeats an acceptance of the same two versions.
func signedAlready(r *http.Request, d *common.Deps) bool {
	ns, st := loadTermsNotices(r.Context(), d)
	for _, n := range ns {
		if n.AcceptRequired && n.Version == r.Form.Get("version") && n.DPAVersion == r.Form.Get("dpa_version") {
			return st[n.ID].AcceptedAt != ""
		}
	}
	return false
}

func registerTermsOpening(mux *http.ServeMux, d *common.Deps) *termsOpening {
	o := &termsOpening{d: d, passed: newPromptedSessions(1024)}
	posRepo := data.NewPOSRepo(d.Db)
	goTo := func(w http.ResponseWriter, dest string) {
		w.Header().Set("HX-Redirect", dest)
		w.WriteHeader(http.StatusOK)
	}
	refuse := func(w http.ResponseWriter, r *http.Request, key string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<span class="error" role="alert" dir="auto">%s</span>`, html.EscapeString(httpx.T(httpx.RequestLocale(r), key)))
	}
	// again shows the window anew: what the person read has changed.
	again := func(w http.ResponseWriter, next string) {
		if next == "/" {
			goTo(w, termsSignPath)
			return
		}
		goTo(w, termsSignURL(next))
	}
	// over ends this opening, with an answer or because of a failure: a failure
	// never locks the till, and nobody is asked twice in one opening.
	over := func(r *http.Request) {
		if key, ok := openingKey(r); ok {
			o.passed.add(key)
		}
	}
	failed := func(w http.ResponseWriter, r *http.Request, err error) {
		over(r)
		if !respondSettingsSyncError(w, r, err) {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "terms_sign", err)
		}
	}
	// signed is the last view of the window: what was signed. It closes by itself.
	signed := func(w http.ResponseWriter, r *http.Request, version, dpa, next string) {
		w.Header().Set("HX-Retarget", termsSignedTarget)
		w.Header().Set("HX-Reswap", "innerHTML")
		httpx.RenderPartial("ui/partials/terms_signed.html", map[string]any{"version": version, "dpaVersion": dpa, "next": next})(w, r)
	}
	// pressed is what both answers check first. ok false: the reply is written.
	pressed := func(w http.ResponseWriter, r *http.Request) (n termsnotice.Notice, next string, ok bool) {
		_ = r.ParseForm()
		next = safeSignNext(r.Form.Get("next"))
		n, ask, err := termsToChoose(r.Context(), d)
		switch {
		case err != nil:
			failed(w, r, err)
		case !ask: // answered in the meantime, here or elsewhere
			over(r)
			if r.URL.Path != termsSignPathAccept || !signedAlready(r, d) {
				goTo(w, next)
				break
			}
			signed(w, r, r.Form.Get("version"), r.Form.Get("dpa_version"), next)
		case r.Form.Get("version") != n.Version || r.Form.Get("dpa_version") != n.DPAVersion:
			again(w, next) // the page showed other versions
		default:
			return n, next, true
		}
		return n, next, false
	}
	role := func(r *http.Request, elev elevationCheck) string {
		if u, ok := auth.FromContext(r.Context()); ok && elev.Outcome != elevated {
			return u.Role
		}
		return ""
	}
	send := func(ctx context.Context) {
		if !enroll.Stopped(ctx, d.Settings) {
			requestOperatorCheckin(d, operatorCheckinWindow)
		}
		publishTermsNotices(ctx, d)
	}

	mux.HandleFunc("GET /terms-sign", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		locale := httpx.RequestLocale(r)
		next := safeSignNext(r.URL.Query().Get("next"))
		n, ask, err := termsToChoose(ctx, d)
		if err != nil {
			logging.L().Errorf("terms: the page was not shown, the record could not be read: %v", err)
			over(r)
		}
		// An open sale is finished first; the gate asks after it.
		if err != nil || !ask || saleRunning(d) {
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
		recordTermsShown(r, d, posRepo, n, false)
		st, err := changeTermsNotice(ctx, d, elevationCheck{ActorID: settingsActorID(r)}, func(cur termsnotice.State) (termsnotice.State, bool) {
			return termsnotice.ChoiceShown(cur, n, termsNoticeNow(), choiceTextHash(n))
		})
		if err != nil {
			// A till that cannot write (disk full) cannot store an answer either:
			// it opens, and asks at the next opening.
			logging.L().Errorf("terms: the page was not shown, its showing could not be stored: %v", err)
			over(r)
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
		view := termsSignFields(n)
		view["next"] = next
		if key, ok := openingKey(r); ok { // opened by the person, after "I may not decide this"
			view["passed"] = o.passed.has(key)
		}
		view["text"], view["withoutText"] = choiceTextHash(n), withoutTextKey(n.StopOn)
		view["day"] = isoDay(termsnotice.ChoiceLastDay(n, st[n.ID], termsNoticeNow()), locale)
		title := "terms.sign.title"
		if view["locked"] = n.Locked; n.Locked {
			title = "terms.sign.locked_title"
		}
		view["title"] = httpx.T(locale, title)
		httpx.Render("ui/pages/terms_sign.html", map[string]any{
			"title": view["title"], "theme": d.ResolvedTheme(r), "menuItems": d.MenuSnapshot(), "view": view,
		})(w, r)
	})

	mux.HandleFunc("POST /api/terms-sign", func(w http.ResponseWriter, r *http.Request) {
		n, next, ok := pressed(w, r)
		if !ok {
			return
		}
		ctx, locale := r.Context(), httpx.RequestLocale(r)
		// Before the PIN prompt: a refused press must not use up a PIN.
		name, ok := signedName(r.Form.Get("signed_name"))
		if !ok {
			refuse(w, r, msgTermsNameRequired)
			return
		}
		if !termsTicked(r) {
			refuse(w, r, msgTermsTickRequired)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, termsSignPathAccept, "#terms-sign-msg",
				httpx.T(locale, "elevation.summary.terms_accept"), []elevationHiddenField{
					{Name: "version", Value: n.Version}, {Name: "dpa_version", Value: n.DPAVersion},
					{Name: "accept_terms", Value: "on"}, {Name: "signed_name", Value: name}, {Name: "next", Value: next},
				}, elev)
			return
		}
		first, err := storeSignedTerms(ctx, d, elev, n, role(r, elev), locale, name)
		if err != nil {
			failed(w, r, err)
			return
		}
		if first {
			settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditAccepted, map[string]any{
				"terms_version": n.Version, "dpa_version": n.DPAVersion, "locale": locale, "role": role(r, elev), "app_version": buildinfo.Version, "at": "opening",
			})
		}
		over(r)
		send(ctx)
		signed(w, r, n.Version, n.DPAVersion, next)
	})

	mux.HandleFunc("POST /api/terms-sign/without-cloud", func(w http.ResponseWriter, r *http.Request) {
		n, next, ok := pressed(w, r)
		if !ok {
			return
		}
		ctx, locale := r.Context(), httpx.RequestLocale(r)
		text, summary := choiceTextHash(n), "elevation.summary.terms_without"
		if shown := r.Form.Get("text"); shown != "" && shown != text {
			again(w, next) // the page said something else about this answer
			return
		}
		if n.StopOn {
			summary = "elevation.summary.terms_without_now"
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, termsSignPathDecline, "#terms-sign-msg",
				httpx.T(locale, summary), []elevationHiddenField{
					{Name: "version", Value: n.Version}, {Name: "dpa_version", Value: n.DPAVersion}, {Name: "text", Value: text}, {Name: "next", Value: next},
				}, elev)
			return
		}
		// An acceptance of an earlier day is over: it is never sent again, and
		// Settings no longer says that the terms are accepted.
		if _, st := loadTermsNotices(ctx, d); st[n.ID].ChoiceShownAt != "" {
			if err := enroll.ClearTermsAcceptance(ctx, d.Settings); err != nil {
				failed(w, r, err)
				return
			}
		}
		by := elev.ActorID
		if elev.Outcome == elevated {
			by = elev.ApproverID
		}
		var first, shown bool
		st, err := changeTermsNotice(ctx, d, elev, func(cur termsnotice.State) (termsnotice.State, bool) {
			shown = cur[n.ID].ChoiceShownAt != ""
			cur, first = termsnotice.Decline(cur, n, termsNoticeNow(), by, role(r, elev))
			return cur, first
		})
		switch {
		case err != nil:
			failed(w, r, err)
			return
		case !shown: // a press without the page is no answer
			again(w, next)
			return
		case first:
			settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditDeclined, map[string]any{
				"terms_version": n.Version, "dpa_version": n.DPAVersion, "locale": locale, "role": role(r, elev), "app_version": buildinfo.Version,
				"text_sha256": text, "last_day": termsnotice.ChoiceLastDay(n, st[n.ID], termsNoticeNow()),
			})
		}
		over(r)
		send(ctx)
		goTo(w, next)
	})

	mux.HandleFunc("POST /api/terms-sign/may-not-decide", func(w http.ResponseWriter, r *http.Request) {
		n, next, ok := pressed(w, r)
		if !ok {
			return
		}
		key, signedIn := openingKey(r)
		if !signedIn || !canPerform(d, r, "settings") {
			again(w, next)
			return
		}
		ctx, elev := r.Context(), elevationCheck{ActorID: settingsActorID(r)}
		var shown, first bool
		st, err := changeTermsNotice(ctx, d, elev, func(cur termsnotice.State) (termsnotice.State, bool) {
			shown = cur[n.ID].ChoiceShownAt != ""
			cur, first = termsnotice.MayNotDecide(cur, n, termsNoticeNow(), role(r, elev))
			return cur, first
		})
		if err != nil { // it answers nothing, so the till opens all the same
			logging.L().Warnf("terms: \"I may not decide this\" was not stored: %v", err)
		} else if !shown {
			again(w, next)
			return
		} else {
			settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditUndecided, map[string]any{
				"terms_version": n.Version, "dpa_version": n.DPAVersion, "role": role(r, elev), "app_version": buildinfo.Version,
				"last_day": termsnotice.ChoiceLastDay(n, st[n.ID], termsNoticeNow()),
			})
		}
		o.passed.add(key)
		if first {
			send(ctx)
		}
		goTo(w, next)
	})
	return o
}
