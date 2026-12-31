package pages

// The accept half of the terms page (ADR-0289 amendment 2026-12-31): the
// cloud has no acceptance on record for this shop. Same page, gate and rules
// as the change notice (terms_notice.go); never over a sale, never blocking.

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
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

func termsAskView(n termsnotice.Notice, e termsnotice.Entry, locale string) map[string]any {
	v := map[string]any{
		"id": n.ID, "version": n.Version, "dpaVersion": n.DPAVersion,
		"termsURL": n.URL, "termsHref": termsAskHref(n.URL), "termsQR": template.URL(qrDataURI(n.URL, 180)),
		"dpaURL": n.DPAURL, "dpaHref": termsAskHref(n.DPAURL), "dpaQR": template.URL(qrDataURI(n.DPAURL, 180)),
		"accepted": e.AcceptedAt != "",
	}
	if t, err := time.Parse(time.RFC3339, e.AcceptedAt); err == nil {
		v["doneLine"] = fmt.Sprintf(httpx.T(locale, "terms.accept.done"), httpx.FormatDate(t.Local(), locale))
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
	if err := enroll.RecordTermsAcceptanceOf(ctx, d.Settings, locale, shownDPAVersion(ctx, d)); err != nil {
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
	by := elev.ActorID
	if elev.Outcome == elevated {
		by = elev.ApproverID
	}
	_, err = changeTermsNotice(ctx, d, elev, func(cur termsnotice.State) (termsnotice.State, bool) {
		cur, first = termsnotice.Accept(cur, n, termsnotice.AcceptInput{
			Now: termsNoticeNow(), By: by, Role: role, Locale: locale, AppVersion: buildinfo.Version, InSettings: inSettings,
		})
		return cur, first
	})
	return first, err
}

func registerTermsAccept(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	mux.HandleFunc("POST /api/terms-notice/accept", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		ctx := r.Context()
		locale := httpx.RequestLocale(r)
		id := r.Form.Get("id")
		ns, st := loadTermsNotices(ctx, d)
		n, ok := findTermsNotice(ns, id)
		// The page must show the two versions this till is asked for now.
		if !ok || !n.AcceptRequired || n.Version != r.Form.Get("version") || n.DPAVersion != r.Form.Get("dpa_version") || (d.Cfg != nil && d.Cfg.Demo) {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "common.error.server", "terms_accept", fmt.Errorf("stale or unknown ask %q", id))
			return
		}
		if refuseUnshownTermsNotice(w, r, st[n.ID], n.ID) {
			return
		}
		// Before the PIN prompt: a refused press must not use up a PIN.
		if !termsTicked(r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<span class="error">%s</span>`, html.EscapeString(httpx.T(locale, "terms.accept.tick_required")))
			return
		}
		next := safeTermsNoticeNext(r.Form.Get("next"))
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, termsnotice.PathAccept, "#terms-notice-msg",
				httpx.T(locale, "elevation.summary.terms_accept"), []elevationHiddenField{
					{Name: "id", Value: id}, {Name: "version", Value: n.Version}, {Name: "dpa_version", Value: n.DPAVersion},
					{Name: "accept_terms", Value: "on"}, {Name: "next", Value: next}, {Name: "prompt", Value: r.Form.Get("prompt")},
				}, elev)
			return
		}
		role := ""
		if u, ok := auth.FromContext(ctx); ok && elev.Outcome != elevated {
			role = u.Role
		}
		first, err := acceptTermsAsk(ctx, d, elev, n, role, locale, false)
		if err == nil && first {
			// What Settings shows. Not sent yet: the next check-in sends it.
			err = enroll.RecordTermsAcceptanceOf(ctx, d.Settings, locale, n.DPAVersion)
		}
		if err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		if first {
			settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditAccepted, map[string]any{
				"terms_version": n.Version, "dpa_version": n.DPAVersion, "locale": locale, "role": role, "app_version": buildinfo.Version,
			})
			if !enroll.Stopped(ctx, d.Settings) {
				requestOperatorCheckin(d, operatorCheckinWindow)
			}
		}
		publishTermsNotices(ctx, d)
		if r.Form.Get("prompt") == "true" {
			w.Header().Set("HX-Redirect", next)
		} else {
			w.Header().Set("HX-Refresh", "true")
		}
		w.WriteHeader(http.StatusOK)
	})
}
