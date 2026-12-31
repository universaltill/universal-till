package pages

// The "notice read" screen (ut-docs#7716, epic #7714, ADR-0238 amendment
// 2026-12-04; wording and rules: the legal record of that date).
//
// What it is: the notice of what a till tells Universal Till, shown again
// after an update and in setup, with a statement-of-fact button "I have read
// this" that records which version a manager read and when. It is not an
// agreement: what the notice describes happens whether or not a button is
// pressed, and it NEVER blocks a sale (no dialog, no lock, exempt sale
// surfaces, cashiers and customer pages never see it).
//
// The choice block's tick acts on its own through its own endpoint
// (shopDetailsSetSharing); neither button writes the sharing state.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/language"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

const noticeReadDefaultNext = "/settings#settings-privacy"

// safeNoticeReadNext keeps only a same-origin relative path; anything else,
// and the page itself, falls back to the Privacy card.
func safeNoticeReadNext(raw string) string {
	if raw == "" {
		return noticeReadDefaultNext
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, `\`) ||
		strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return noticeReadDefaultNext
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Path == noticeread.PathPage || u.Path == nameShopPath {
		return noticeReadDefaultNext
	}
	return raw
}

// noticeLangField is the hidden field of every form that confirms the notice:
// {{ noticelang }}, the language the page drew it in (ut-docs#9045). A pack can
// arrive between drawing and pressing, so it is not worked out again.
const noticeLangField = "notice_lang"

// shownNoticeLocale is the language to record for a confirmed notice: the
// posted field, believed only when it is "en" or the request's own language.
// Missing (a page opened before the field existed) or anything else is "en":
// the record never claims a language that may not have been on screen.
func shownNoticeLocale(r *http.Request) string {
	posted := canonicalTag(r.PostFormValue(noticeLangField))
	if posted == "" || posted != canonicalTag(httpx.RequestLocale(r)) {
		return "en"
	}
	return posted
}

// canonicalTag is tag in BCP 47 spelling ("AR" → "ar", "ar_qa" → "ar-QA"),
// "" when it is not a language tag.
func canonicalTag(tag string) string {
	t, err := language.Parse(tag)
	if err != nil {
		return ""
	}
	return t.String()
}

// changedLine is the "this notice has changed" line for a receipt of an
// older version, or "" when no per-version summary key exists (none exists
// for the first version, v4). t is the translator.
func changedLine(version string, t func(string) string) string {
	key := "notice.read.changed." + version
	summary := t(key)
	if summary == key || strings.TrimSpace(summary) == "" {
		return ""
	}
	return fmt.Sprintf(t("notice.read.changed"), summary)
}

// readKeys are the settings the choice block shows.
func choiceKeys() []string {
	keys := []string{shopdetails.KeyCity, shopdetails.KeySharing, shopdetails.KeyNoticeVersion, shopdetails.KeyChangedAt,
		shopdetails.KeyWithdrawPending, shopdetails.KeyCloudState, shopdetails.KeyCloudAt, shopdetails.KeyCloudReport,
		enroll.KeyStopped, common.KeyCountry}
	for _, f := range shopdetails.Fields {
		keys = append(keys, shopdetails.SettingKey(f))
	}
	return append(keys, shopdetails.KeyStreet, shopdetails.KeyNumber)
}

// noticeReadChoiceView is the choice block's data: the tick state, the
// entered details (read-only) and the Settings status line.
func noticeReadChoiceView(r *http.Request, d *common.Deps) map[string]any {
	all := map[string]string{}
	for _, k := range choiceKeys() {
		v, _, _ := d.Settings.Get(r.Context(), k)
		all[k] = strings.TrimSpace(v)
	}
	v := shopDetailsCardView(r, d, all)
	det := shopdetails.Load(func(k string) string { return all[k] })
	var rows []map[string]string
	for _, spec := range detailFieldSpecs() {
		if val := det.Get(spec.Name); val != "" {
			rows = append(rows, map[string]string{"label": spec.LabelKey, "value": val, "dir": spec.Dir})
		}
	}
	v["rows"] = rows
	v["hasDetails"] = !det.Empty()
	return v
}

func renderNoticeReadChoice(w http.ResponseWriter, r *http.Request, d *common.Deps, extra map[string]any) {
	v := noticeReadChoiceView(r, d)
	for k, x := range extra {
		v[k] = x
	}
	httpx.RenderPartial("ui/partials/notice_read_choice.html", v)(w, r)
}

// noticeReadBannerDue: the reminder line between prompts. Managers only,
// never on the sale screen, the notice page or name-shop, and never beside
// the name-shop banner (priority: name-shop > this > the shop-details one).
func noticeReadBannerDue(r *http.Request, d *common.Deps) bool {
	if onSaleScreen(r) || onNameShopPage(r) || onPagePath(r, noticeread.PathPage) || !canPerform(d, r, "settings") {
		return false
	}
	ctx := r.Context()
	if v, ok, err := d.Settings.Get(ctx, common.KeyStoreName); err != nil || (ok && config.IsPlaceholderStoreName(v)) {
		return false
	}
	if done, _, err := d.Settings.Get(ctx, "setup.completed"); err != nil || done != "true" {
		return false
	}
	return noticeread.Due(noticeread.Load(ctx, d.Settings), time.Now(), noticeReadFlags(r, d)).Banner
}

// writeNoticeSettings stores counters and receipt keys shop-wide.
func writeNoticeSettings(ctx context.Context, d *common.Deps, elev elevationCheck, kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	return saveShopSettings(ctx, d, elev, kv)
}

func registerNoticeRead(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("GET /notice-read", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		locale := httpx.RequestLocale(r)
		prompt := r.URL.Query().Get("prompt") == "1"
		next := safeNoticeReadNext(r.URL.Query().Get("next"))
		// Rendering the full text to a manager is what "the notice was
		// shown" means (v3 behaviour, now v4).
		if err := enroll.MarkNoticeShown(ctx, d.Settings, time.Now()); err != nil {
			logging.L().Warnf("notice-read: remember that the registration notice was shown: %v", err)
		}
		st := noticeread.Load(ctx, d.Settings)
		// Counters are shop-wide and kept by the main till; a joined till
		// only reads (it never gets the automatic prompt).
		if !tillFollowsMain(ctx, d) {
			elev := settingsChangeCheck(d, r, "settings", "")
			if err := writeNoticeSettings(ctx, d, elev, noticeread.Shown(st, time.Now(), prompt)); err != nil {
				logging.L().Warnf("notice-read: counters not stored: %v", err)
			}
		}
		surface := noticeread.SurfaceSettings
		if prompt {
			surface = noticeread.SurfaceUpdatePrompt
		}
		tr := func(k string) string { return httpx.T(locale, k) }
		httpx.Render("ui/pages/notice_read.html", map[string]any{
			"title":     tr("notice.read.title"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"view": map[string]any{
				"next": next, "surface": surface, "prompt": prompt,
				"hasReceipt":     st.HasReceipt(),
				"changedLine":    changedLine(noticeread.CheckinVersion, tr),
				"checkinVersion": noticeread.CheckinVersion, "detailsVersion": noticeread.DetailsVersion,
				"choice": noticeReadChoiceView(r, d),
				"ltr":    false,
			},
		})(w, r)
	})

	mux.HandleFunc("POST /api/notice-read/confirm", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		ctx := r.Context()
		locale := httpx.RequestLocale(r)
		// A stale page (older notice versions) is refused before anything is
		// checked or stored.
		if r.Form.Get("checkin_version") != noticeread.CheckinVersion || r.Form.Get("details_version") != noticeread.DetailsVersion {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "common.error.server", "notice_read_confirm", fmt.Errorf("stale notice versions"))
			return
		}
		surface := r.Form.Get("surface")
		if surface != noticeread.SurfaceUpdatePrompt && surface != noticeread.SurfaceSettings {
			surface = noticeread.SurfaceSettings
		}
		next := safeNoticeReadNext(r.Form.Get("next"))
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			hidden := []elevationHiddenField{
				{Name: "checkin_version", Value: noticeread.CheckinVersion},
				{Name: "details_version", Value: noticeread.DetailsVersion},
				{Name: "surface", Value: surface}, {Name: "next", Value: next},
				{Name: noticeLangField, Value: shownNoticeLocale(r)},
			}
			renderElevationPrompt(w, r, noticeread.PathConfirm, "#notice-read-msg",
				httpx.T(locale, "elevation.summary.notice_read"), hidden, elev)
			return
		}
		by := elev.ActorID
		if elev.Outcome == elevated {
			by = elev.ApproverID
		}
		now := time.Now()
		shown := shownNoticeLocale(r)
		st := noticeread.Load(ctx, d.Settings)
		first := !st.HasReceipt()
		kv := noticeread.Receipt(st, noticeread.ReadInput{
			Now: now, Locale: shown, Surface: surface, By: by,
			AppVersion: buildinfo.Version, DeviceID: tillDeviceID(ctx, d),
		})
		if err := writeNoticeSettings(ctx, d, elev, kv); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		// The page showed the v4 text: the till has shown it (idempotent).
		if err := enroll.MarkNoticeShown(ctx, d.Settings, now); err != nil {
			logging.L().Warnf("notice-read: remember that the registration notice was shown: %v", err)
		}
		noticeread.SetPending(false)
		if first {
			settingsAudit(r, posRepo, elev, "settings", "shop.notice", noticeread.AuditRead, map[string]any{
				"checkin_notice_version": noticeread.CheckinVersion, "shop_details_notice_version": noticeread.DetailsVersion,
				"screen_text_version": noticeread.ScreenVersion, "surface": surface, "locale": shown,
			})
			if !enroll.Stopped(ctx, d.Settings) {
				requestOperatorCheckin(d, operatorCheckinWindow)
			}
		}
		if surface == noticeread.SurfaceSettings {
			w.Header().Set("HX-Refresh", "true") // same page: show the "done" line
		} else {
			w.Header().Set("HX-Redirect", next)
		}
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /api/notice-read/later", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		next := safeNoticeReadNext(r.Form.Get("next"))
		st := noticeread.Load(ctx, d.Settings)
		if !st.HasReceipt() && !tillFollowsMain(ctx, d) {
			elev := settingsChangeCheck(d, r, "settings", "")
			now := time.Now()
			if err := writeNoticeSettings(ctx, d, elev, noticeread.Postpone(st, now)); err != nil {
				if !respondSettingsSyncError(w, r, err) {
					http.Error(w, "could not save", http.StatusInternalServerError)
				}
				return
			}
			settingsAudit(r, posRepo, elev, "settings", "shop.notice", noticeread.AuditPostponed, map[string]any{
				"checkin_notice_version": noticeread.CheckinVersion, "postponed_count": st.Normalized().PostponedCount + 1,
			})
		}
		w.Header().Set("HX-Redirect", next)
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /api/notice-read/sharing", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		ctx := r.Context()
		locale := httpx.RequestLocale(r)
		raw := r.Form.Get("share")
		if raw != shopdetails.SharingOn && raw != shopdetails.SharingOff {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "settings.error.save_failed", "notice_read_sharing", fmt.Errorf("share must be on or off"))
			return
		}
		share := raw == shopdetails.SharingOn
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			w.Header().Set("HX-Retarget", "#notice-read-msg")
			w.Header().Set("HX-Reswap", "innerHTML")
			renderElevationPrompt(w, r, noticeread.PathSharing, "#notice-read-msg",
				httpx.T(locale, "elevation.summary.shop_details"),
				[]elevationHiddenField{{Name: "share", Value: raw}}, elev)
			return
		}
		res, err := shopDetailsSetSharing(ctx, d, elev, share, time.Now())
		if err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		if res.Changed {
			settingsAudit(r, posRepo, elev, "settings", shopdetails.KeySharing, auditShopDetailsSharing,
				shopDetailsAuditPayload(res.Details, res.Sharing))
			// "When your main till next connects" must be prompt, also while
			// "Send usage facts" is off (an operator check-in is allowed).
			if res.Withdraw || (share && !res.Details.Empty()) {
				requestOperatorCheckin(d, operatorCheckinWindow)
			}
		}
		w.Header().Set("HX-Retarget", "#notice-read-choice")
		w.Header().Set("HX-Reswap", "outerHTML")
		renderNoticeReadChoice(w, r, d, nil)
		// Clear the elevation prompt's slot (out of band).
		_, _ = w.Write([]byte(`<div id="notice-read-msg" hx-swap-oob="true" aria-live="polite"></div>`))
	})

	mux.HandleFunc("GET /ui/notice-read-banner", func(w http.ResponseWriter, r *http.Request) {
		if !noticeReadBannerDue(r, d) {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/notice_read_banner.html", map[string]any{})(w, r)
	})
}

// tillDeviceID is this till's cloud device id (local evidence only; "" when
// the till has none yet).
func tillDeviceID(ctx context.Context, d *common.Deps) string {
	v, _, _ := d.Settings.Get(ctx, "marketplace.device_id")
	return strings.TrimSpace(v)
}

// recordSetupNoticeRead is the wizard's end of the notice-read screen: the
// toggle "I have read this" on the notice step. Pressed: the receipt
// (surface wizard, read_by "setup"; nobody is signed in yet, so the cloud
// block carries the role "setup" and no id). Not pressed: a postponement
// (count 1, next prompt not before +24h), so the first manager sign-in does
// not prompt again straight away. Never required; best effort (a failure is
// logged, setup still finishes). Local write: a till in setup is a main till.
// shown is shownNoticeLocale of the wizard's form, taken before finishing
// changed the shop's language; it is stored as given (ut-docs#9045).
func recordSetupNoticeRead(ctx context.Context, d *common.Deps, posRepo *data.POSRepo, adminID string, pressed bool, shown string, now time.Time, nowStamp string) {
	st := noticeread.Load(ctx, d.Settings)
	if st.HasReceipt() {
		return
	}
	var kv map[string]string
	action := noticeread.AuditRead
	payload := map[string]any{"checkin_notice_version": noticeread.CheckinVersion,
		"shop_details_notice_version": noticeread.DetailsVersion, "screen_text_version": noticeread.ScreenVersion,
		"surface": noticeread.SurfaceWizard, "locale": shown}
	if pressed {
		kv = noticeread.Receipt(st, noticeread.ReadInput{Now: now, Locale: shown, Surface: noticeread.SurfaceWizard,
			By: noticeread.ActorSetup, AppVersion: buildinfo.Version, DeviceID: tillDeviceID(ctx, d)})
		noticeread.SetPending(false)
	} else {
		kv = noticeread.Postpone(st, now)
		kv[noticeread.KeyLastPromptAt] = now.UTC().Format(time.RFC3339)
		action = noticeread.AuditPostponed
		noticeread.SetPending(true)
		payload = map[string]any{"checkin_notice_version": noticeread.CheckinVersion, "postponed_count": 1}
	}
	// settings-write:allow first-boot wizard: runs before this till follows a main till (same reason as setup_page.go)
	if err := d.Settings.SetMany(ctx, kv); err != nil {
		logging.L().Warnf("setup wizard: notice-read record not stored: %v", err)
		return
	}
	if err := posRepo.InsertAudit(ctx, nil, adminID, "settings", "shop.notice", action, payload, nowStamp, ""); err != nil {
		logging.L().Warnf("setup wizard: notice-read audit failed: %v", err)
	}
}
