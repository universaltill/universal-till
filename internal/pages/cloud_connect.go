package pages

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/universaltill/universal-till/internal/credheal"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// subscriptionCardHref is where the till shows the plan: Settings > Tills &
// devices > Shop and sync > Your plan (the #subscription anchor inside that
// card, ut-docs#7173). A paid shop, or a shop that already has an owner,
// manages its plan there.
const subscriptionCardHref = "/settings#subscription"

// paidPlanActive reports whether this till has an active paid plan (cached
// entitlement only, no network).
func paidPlanActive(d *common.Deps, r *http.Request, locale string) (subscriptionView, bool) {
	v := subscriptionViewFor(r.Context(), d.Settings, time.Now(), locale)
	return v, v.State == "active" && v.hasPaidPlan()
}

// cloudPageRefreshWait is how long opening /cloud waits for the cloud's answer
// when the cache shows no paid plan; a var so a test can shorten it.
var cloudPageRefreshWait = 2 * time.Second

// refreshPlanIfUnpaid is paidPlanActive for a page that pitches the cloud. The
// till only learns a plan the cloud granted (an admin grant, a trial started in
// my., a payment) at its next check-in, so a shop that already has one was
// still shown "Local" and offered a trial it then could not start (Aravira,
// 2026-12-18). With no paid plan cached it asks for a check-in now: the shared
// kick floor throttles repeat opens, wait > 0 holds the page briefly for the
// answer (offline: it just reads the cache), wait == 0 only kicks, so the next
// view is fresh. A till with no cloud credentials, or one that follows a main
// till (it never checks in itself), has nothing to refresh.
func refreshPlanIfUnpaid(d *common.Deps, r *http.Request, locale string, wait time.Duration) (subscriptionView, bool) {
	v, paid := paidPlanActive(d, r, locale)
	if paid || d == nil || d.Settings == nil || d.Cfg == nil || !enroll.HasCredentials(d.Cfg) || enroll.CurrentStatus().ViaMainTill {
		return v, paid
	}
	if wait > 0 {
		if _, err := operatorCheckinAndWait(r.Context(), d, entitlement.KeyLastConfirmedAt, wait); err != nil {
			return v, false
		}
	} else if claimRefreshKick() {
		requestOperatorCheckin(d, operatorCheckinWindow)
	}
	return paidPlanActive(d, r, locale)
}

// storeClaimed reports whether the cloud last said this shop has an owner
// (entitlement.KeyStoreClaimed, written by each check-in). Unknown is false:
// a till the cloud never told keeps the page as it was.
func storeClaimed(d *common.Deps, r *http.Request) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	claimed, known := entitlement.StoreClaimed(r.Context(), d.Settings)
	return known && claimed
}

// cloudPageGoesToPlan: /cloud sends the shop to its plan instead of the
// email box when the plan is paid, or when the cloud says the shop already
// has an owner — a claim could only end in the cloud's 409 (tablet,
// 2026-12-21). A joined till keeps its "the main till connects the shop"
// note: it never had the email box, and its plan card has no actions.
func cloudPageGoesToPlan(paid, claimed, viaMainTill bool) bool {
	return paid || (claimed && !viaMainTill)
}

// cloudLocale clamps a request locale before it is sent to the cloud or stored
// with the terms: a shipped locale's primary subtag, else the till's own
// default (a hostile ?lang= never leaves the till).
func cloudLocale(raw string) string {
	l := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.IndexAny(l, "-_"); i >= 0 {
		l = l[:i]
	}
	if len(l) >= 2 && len(l) <= 8 {
		for _, a := range httpx.AvailableLocales() {
			if strings.EqualFold(a, l) {
				return l
			}
		}
	}
	if def := strings.ToLower(httpx.DefaultLocale()); len(def) >= 2 && len(def) <= 8 {
		return def
	}
	return "en"
}

// registerCloudConnect: GET /cloud is the one simple page for starting the
// cloud (onboarding items 3/7/12, owner 2026-12-07): why, an email box, and a
// pairing-code field for an account that already exists. POST
// /api/enrol/claim-email asks the cloud to mail a one-time link; clicking it
// signs the owner in and claims this till's shop. The till never sees the link.
func registerCloudConnect(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	mux.HandleFunc("GET /cloud", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		// A shop on an active paid plan is not pitched a trial: its plan is
		// managed on the Settings subscription card.
		// A shop that already has an owner is not asked for an email either
		// (tablet, 2026-12-21): the claim can only end in the cloud's 409. Its
		// plan card has "Renew or change plan", which opens this shop's plans
		// (a trial included) for the owner's own account.
		_, paid := refreshPlanIfUnpaid(d, r, httpx.RequestLocale(r), cloudPageRefreshWait)
		if cloudPageGoesToPlan(paid, storeClaimed(d, r), enroll.CurrentStatus().ViaMainTill) {
			http.Redirect(w, r, subscriptionCardHref, http.StatusSeeOther)
			return
		}
		st := enroll.CurrentStatus()
		httpx.Render("ui/pages/cloud_connect.html", map[string]any{
			"title":       httpx.T(httpx.ResolveLocale(w, r), "cloud.connect.title"),
			"theme":       d.ResolvedTheme(r),
			"registered":  st.Registered,
			"viaMainTill": st.ViaMainTill,
			"linkOutOK":   accountLinkOutAllowed(),
			"trial":       planPurchaseAllowed(),
			"terms":       termsView(r.Context(), d, httpx.ResolveLocale(w, r)),
		})(w, r)
	})
	mux.HandleFunc("POST /api/enrol/claim-email", func(w http.ResponseWriter, r *http.Request) {
		locale := cloudLocale(httpx.RequestLocale(r)) // never a raw ?lang= (it goes to the cloud)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		ticked, done := termsBox(w, r, d, locale)
		if done {
			return
		}
		addr, err := mail.ParseAddress(stripAllSpace(r.Form.Get("email")))
		if err != nil || len(addr.Address) > 254 || !strings.Contains(addr.Address, ".") {
			fmt.Fprintf(w, `<span class="error" role="alert">✗ %s</span>`, html.EscapeString(httpx.T(locale, "cloud.connect.email_invalid")))
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/enrol/claim-email", "#cloud-email-msg",
				httpx.T(locale, "elevation.summary.enrol_claim_email"),
				[]elevationHiddenField{{Name: "accept_terms", Value: r.Form.Get("accept_terms")}, {Name: "dpa_version", Value: r.Form.Get("dpa_version")}, {Name: "email", Value: addr.Address}}, elev)
			return
		}
		// The terms come first (owner 2026-12-07): stored here, then sent to the
		// cloud, and only then is the link emailed.
		if ticked {
			if err := takeTermsBox(r.Context(), d, elev, locale); err != nil {
				logging.L().Errorf("cloud connect: record terms acceptance: %v", err)
				fmt.Fprintf(w, `<span class="error" role="alert">✗ %s</span>`, html.EscapeString(httpx.T(locale, "settings.error.save_failed")))
				return
			}
		}
		// Idempotent: terms the cloud already has are neither re-sent nor
		// audited again on every press.
		if !enroll.TermsSent(r.Context(), d.Settings) {
			if err := enroll.SendTermsAcceptance(r.Context(), d.Cfg, d.Settings); err != nil {
				logging.L().Warnf("cloud connect: terms send failed: %v", err)
				key := "settings.enrol.terms.send_failed"
				switch {
				case errors.Is(err, enroll.ErrTermsChanged):
					key = "settings.enrol.terms.changed"
					requestOperatorCheckin(d, operatorCheckinWindow) // asks again with the new version
				case enroll.IsServiceRefused(err):
					key = "settings.enrol.service_unavailable"
				case errors.Is(err, enroll.ErrTillNotRegistered):
					key = "settings.enrol.not_registered"
				}
				fmt.Fprintf(w, `<span class="error" role="alert">✗ %s</span>`, html.EscapeString(httpx.T(locale, key)))
				return
			}
			settingsAudit(r, posRepo, elev, "enrollment", enroll.CurrentStatus().StoreID, "terms_accepted", map[string]any{"terms_version": enroll.TermsVersion})
		}
		if err := enroll.ClaimEmail(r.Context(), d.Cfg, addr.Address, locale); err != nil {
			logging.L().Warnf("claim email failed: %v", err)
			key := "cloud.connect.email_failed" // no answer at all: the connection
			var he *enroll.RegisterHTTPError
			text := ""
			switch {
			case errors.Is(err, enroll.ErrTillNotRegistered):
				key = "settings.enrol.not_registered"
			case enroll.IsServiceRefused(err):
				key = "settings.enrol.service_unavailable"
			case errors.As(err, &he):
				// ADR-0253: each cloud answer has its own plain sentence;
				// the raw body is only logged.
				switch he.Status {
				case http.StatusBadRequest:
					key = "cloud.connect.email_rejected"
				case http.StatusUnauthorized:
					// The cloud refused this till's credential, not a network
					// problem (same mapping as claim-code); tell the heal engine.
					key = "settings.enrol.claim_unauthorized"
					switch he.Code {
					case "unauthorized", "token_retired", "device_revoked":
						credheal.Report(credheal.Signal{Source: "claim", Code: he.Code})
					}
				case http.StatusConflict:
					key = "cloud.connect.email_already_claimed_plan"
					// The cloud's word that the shop has an owner: keep it,
					// so the next open goes to the plan, not back here. The
					// next check-in writes the cloud's own value over it.
					if err := d.Settings.Set(r.Context(), entitlement.KeyStoreClaimed, "true"); err != nil {
						logging.L().Warnf("claim email: remember claimed: %v", err)
					}
				case http.StatusTooManyRequests:
					key = "cloud.connect.email_rate_limited"
					if secs, e := strconv.Atoi(he.RetryAfter); e == nil && secs > 0 && secs < 86400 {
						text = fmt.Sprintf(httpx.T(locale, "cloud.connect.email_rate_limited_wait"), (secs+59)/60)
					}
				case http.StatusServiceUnavailable:
					key = "cloud.connect.email_mail_unavailable"
				default: // 404 (an older cloud) and anything else
					key = "cloud.connect.email_unavailable"
				}
			}
			if text == "" {
				text = httpx.T(locale, key)
			}
			fmt.Fprintf(w, `<span class="error" role="alert">✗ %s</span>`, html.EscapeString(text))
			return
		}
		requestOperatorCheckin(d, claimCheckinWindow)
		// Every answer above is a 200 with a sentence for htmx to swap in, so
		// the page cannot tell them apart by status. This header is set on the
		// sent answer only: the page locks the button for a minute on it alone
		// (app.js), never after an error (review 1220 S1).
		w.Header().Set(claimSentHeader, "1")
		fmt.Fprintf(w, `<p class="cloud-sent" role="status" data-testid="cloud-email-sent">✓ %s</p>`,
			html.EscapeString(fmt.Sprintf(httpx.T(locale, "cloud.connect.email_sent"), addr.Address)))
	})
}

// claimSentHeader marks the one answer of POST /api/enrol/claim-email that
// mailed a link.
const claimSentHeader = "X-UT-Claim-Sent"

// stripAllSpace removes every whitespace character from a typed email address.
// An address never contains one, and a keyboard's autocorrect or a stray space
// key after the dot ("gmail. com") would otherwise turn a right address into
// "That email address does not look right" (owner, Aravira tablet, 2026-12-18).
func stripAllSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
