package pages

// The ask to accept (ADR-0289 amendment 2026-12-31): the cloud has no
// acceptance on record for this shop. It is asked on the opening page
// (terms_opening.go) and can be answered in Settings and on the connect page.

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

// termsAskHref is the address a tap opens: the chrome-less view of the same
// document on store builds, as termsLinkURL. The QR code keeps the full page.
func termsAskHref(u string) string {
	if accountLinkOutAllowed() {
		return u
	}
	return strings.Replace(u, "/legal/", "/app/legal/", 1)
}

// cloudOff: after the answer "without the cloud", whether the cloud service is off
// as far as this till knows. The cloud said that it stops by itself, or that the
// plan has ended (what it answers while the service is stopped).
func cloudOff(ctx context.Context, d *common.Deps, stopOn bool) bool {
	status, _, err := d.Settings.Get(ctx, entitlement.KeySubscriptionStatus)
	return stopOn || err == nil && status == "lapsed"
}

func termsAskView(ctx context.Context, d *common.Deps, n termsnotice.Notice, e termsnotice.Entry, locale string) map[string]any {
	v := map[string]any{
		"version": n.Version, "dpaVersion": n.DPAVersion, "declined": e.AcceptedAt == "" && e.DeclinedAt != "",
		"termsURL": n.URL, "termsHref": termsAskHref(n.URL), "termsQR": template.URL(qrDataURI(n.URL, 180)),
		"dpaURL": n.DPAURL, "dpaHref": termsAskHref(n.DPAURL), "dpaQR": template.URL(qrDataURI(n.DPAURL, 180)),
	}
	if t, err := time.Parse(time.RFC3339, e.AcceptedAt); err == nil {
		v["doneKey"], v["doneDay"] = "terms.accept.done", httpx.FormatDate(t.Local(), locale)
	}
	if v["declined"] == true {
		if t, err := time.Parse(time.RFC3339, e.DeclinedAt); err == nil {
			v["doneKey"], v["doneDay"] = "terms.sign.without_done", httpx.FormatDate(t.Local(), locale)
			v["cloudOff"] = cloudOff(ctx, d, n.StopOn)
		}
	}
	return v
}

// openTermsAsk is the question that waits on this till, if one does.
func openTermsAsk(ctx context.Context, d *common.Deps) (termsnotice.Notice, bool) {
	ns, st := loadTermsNotices(ctx, d)
	for _, n := range termsnotice.Open(ns, st) {
		if n.AcceptRequired {
			return n, true
		}
	}
	return termsnotice.Notice{}, false
}

// shownDPAVersion is the agreement version the accept box names: the one the
// cloud asks for, else the one of this build.
func shownDPAVersion(ctx context.Context, d *common.Deps) string {
	if n, ok := openTermsAsk(ctx, d); ok {
		return n.DPAVersion
	}
	return enroll.DPAVersion
}

// termsBox checks a press on one of the accept boxes outside the accept page
// (Settings, the connect page) before anything is recorded. ticked: the box
// was ticked for the versions shown now. done: the answer is written. Without
// a tick a waiting question leads to the page that asks it: sending an
// acceptance of long ago again answers nothing (review 2026-12-31).
func termsBox(w http.ResponseWriter, r *http.Request, d *common.Deps, locale string) (ticked, done bool) {
	refuse := func(key string) (bool, bool) {
		fmt.Fprintf(w, `<span class="error" role="alert">❌ %s</span>`, html.EscapeString(httpx.T(locale, key)))
		return false, true
	}
	n, asked := openTermsAsk(r.Context(), d)
	accepted := termsAlreadyAccepted(r.Context(), d)
	// No box is offered once accepted, unless the cloud asks: a second press of
	// the same form is no second acceptance.
	if termsTicked(r) && (asked || !accepted) {
		if shown := r.Form.Get("dpa_version"); shown != "" && shown != shownDPAVersion(r.Context(), d) {
			return refuse("settings.enrol.terms.changed")
		}
		return true, false
	}
	if asked {
		w.Header().Set("HX-Redirect", termsnotice.PathPage+"?id="+url.QueryEscape(n.ID))
		return false, true
	}
	if !accepted {
		return refuse("settings.enrol.terms.accept_required")
	}
	return false, false
}

// takeTermsBox records a ticked box and settles the question that waits.
func takeTermsBox(ctx context.Context, d *common.Deps, elev elevationCheck, locale string) error {
	if n, ok := openTermsAsk(ctx, d); ok {
		// The question waits: its record and the acceptance are one write.
		held := heldSettings{d.Settings, map[string]string{}}
		if err := enroll.RecordTermsAcceptanceOf(ctx, held, locale, n.DPAVersion); err != nil {
			return err
		}
		if _, err := acceptTermsAskWith(ctx, d, elev, n, "", locale, true, "", held.kv); err != nil {
			return err
		}
	} else if err := enroll.RecordTermsAcceptanceOf(ctx, d.Settings, locale, shownDPAVersion(ctx, d)); err != nil {
		return err
	}
	settleTermsAsk(ctx, d, elev, locale)
	return nil
}

// settleTermsAsk answers a waiting ask after the box was ticked in Settings or
// on the connect page, so it does not open at the next sign-in.
func settleTermsAsk(ctx context.Context, d *common.Deps, elev elevationCheck, locale string) {
	ns, _ := loadTermsNotices(ctx, d)
	for _, n := range ns {
		if !n.AcceptRequired {
			continue
		}
		if _, err := acceptTermsAsk(ctx, d, elev, n, "", locale, true); err != nil {
			logging.L().Warnf("terms: the waiting question was not settled: %v", err)
		}
	}
	publishTermsNotices(ctx, d)
}

// acceptTermsAsk stores the acceptance in this till's record. first is false
// when there was one already, or the page was never shown.
func acceptTermsAsk(ctx context.Context, d *common.Deps, elev elevationCheck, n termsnotice.Notice, role, locale string, inSettings bool) (first bool, err error) {
	return acceptTermsAskWith(ctx, d, elev, n, role, locale, inSettings, "", nil)
}

// acceptTermsAskWith stores more settings in the same write as the acceptance.
func acceptTermsAskWith(ctx context.Context, d *common.Deps, elev elevationCheck, n termsnotice.Notice, role, locale string, inSettings bool, text string, more map[string]string) (first bool, err error) {
	by := elev.ActorID
	if elev.Outcome == elevated {
		by = elev.ApproverID
	}
	_, err = changeTermsNoticeWith(ctx, d, elev, more, func(cur termsnotice.State) (termsnotice.State, bool) {
		cur, first = termsnotice.Accept(cur, n, termsnotice.AcceptInput{
			Now: termsNoticeNow(), By: by, Role: role, Locale: locale, AppVersion: buildinfo.Version, TextSHA256: text, InSettings: inSettings,
		})
		return cur, first
	})
	return first, err
}
