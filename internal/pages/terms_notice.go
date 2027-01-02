package pages

// The terms change notice (ADR-0289): a new version of the Merchant Terms or
// of the Data Processing Agreement is shown to a manager or the owner, who
// presses "I have read this". Merchant Terms clause 21 names the till as the
// place where a shop without an email address is told.
//
// What it is: a normal page in the base layout (never a dialog; status bar,
// lock and exit stay reachable) with our text for that version, the date it
// applies from, the last day to end the terms without charge (30 days from
// the day THIS shop was first shown the notice), the address of the full
// text and a QR code of it. The button is a statement of fact, not an
// agreement.
//
// What it never does: block a sale. The gate (terms_notice_gate.go) only
// redirects a manager's admin page navigation (never a sale surface) and a
// manager's sign-in, and not while a basket or a tender is open. A cashier sees nothing: the
// notification centre row needs the "settings" action. Demo mode shows
// nothing.
//
// The pure rules are internal/termsnotice; the cloud half is
// internal/cloudsync/terms_notice.go.

import (
	"context"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/termsnotice"
)

const termsNoticeDefaultNext = "/settings"

// termsNoticeNow is the page layer's clock; tests pin it.
var termsNoticeNow = time.Now

// safeTermsNoticeNext keeps only a same-origin relative path that is not the
// notice page itself.
func safeTermsNoticeNext(raw string) string {
	next := safeNoticeReadNext(raw)
	if next == noticeReadDefaultNext || len(next) >= len(termsnotice.PathPage) && next[:len(termsnotice.PathPage)] == termsnotice.PathPage {
		return termsNoticeDefaultNext
	}
	return next
}

// loadTermsNotices reads what this till may show (the build's notices and
// the cloud's last answer) and its own record.
func loadTermsNotices(ctx context.Context, d *common.Deps) ([]termsnotice.Notice, termsnotice.State) {
	return termsnotice.Load(func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return v
	}, termsNoticeStore(d))
}

// termsNoticeStore is the shop this till belongs to now ("" = none yet). The
// stored record counts only for the shop it was made for.
func termsNoticeStore(d *common.Deps) string {
	if d.Cfg == nil {
		return ""
	}
	return enroll.Effective(d.Cfg).Marketplace.StoreID
}

// termsNoticeSettingsRow is the fixed row at the top of Settings: shown to a
// manager while a notice is unread, whether or not the notification centre
// is on and however often "Later" was pressed (legal second read 2026-12-25,
// mechanism 4). nil when there is nothing to show.
func termsNoticeSettingsRow(ctx context.Context, d *common.Deps, isManager bool) map[string]any {
	if !isManager || d == nil || d.Settings == nil || (d.Cfg != nil && d.Cfg.Demo) || !termsnotice.Waiting() {
		return nil
	}
	ns, st := loadTermsNotices(ctx, d)
	open := termsnotice.Open(ns, st)
	if len(open) == 0 {
		return nil
	}
	return map[string]any{"href": termsnotice.PathPage + "?id=" + url.QueryEscape(open[0].ID), "count": len(open), "ask": open[0].AcceptRequired, "locked": open[0].Locked}
}

// publishTermsNotices refreshes what the till shows outside the notice page:
// the in-memory flag the gate reads, and one row per open notice in the
// notification centre (ADR-0193 decision 11: an event notice is a centre row,
// never a new status-bar chip). The row needs the "settings" action, so a
// cashier sees none; it cannot be dismissed and is resolved once the notice
// is read. With the centre off (its default) only the gate tells the
// manager. The demo shows nothing.
func publishTermsNotices(ctx context.Context, d *common.Deps) {
	if d == nil || d.Settings == nil || (d.Cfg != nil && d.Cfg.Demo) {
		termsnotice.Publish(nil, nil)
		return
	}
	ns, st := loadTermsNotices(ctx, d)
	termsnotice.Publish(ns, st)
	if !notify.CenterOn() || d.Notify == nil {
		return
	}
	open := termsnotice.Open(ns, st)
	if len(open) == 0 {
		// Read, or the cloud took every notice back: no row of the kind.
		if err := d.Notify.Resolve(ctx, notify.KindTermsNotice, ""); err != nil {
			logging.L().Warnf("terms notice: resolve the notification rows: %v", err)
		}
		return
	}
	isOpen := map[string]bool{}
	for _, n := range open {
		isOpen[n.ID] = true
		if _, err := d.Notify.Raise(ctx, notify.Item{Kind: notify.KindTermsNotice, Key: n.ID}); err != nil {
			logging.L().Warnf("terms notice: raise the notification row: %v", err)
		}
	}
	// Another notice is still open: drop only the rows of those that were read.
	for _, n := range ns {
		if !isOpen[n.ID] {
			if err := d.Notify.Resolve(ctx, notify.KindTermsNotice, n.ID); err != nil {
				logging.L().Warnf("terms notice: resolve the notification row: %v", err)
			}
		}
	}
}

// changeTermsNotice changes this till's record in one step: change gets the
// record as it is now, not as the page loaded it, so a press and the cloud
// sync's marks never undo each other. The key is per till
// (marketplace.terms_), so saveShopSettings writes it locally on every till.
func changeTermsNotice(ctx context.Context, d *common.Deps, elev elevationCheck, change func(termsnotice.State) (termsnotice.State, bool)) (termsnotice.State, error) {
	return changeTermsNoticeWith(ctx, d, elev, nil, change)
}

// changeTermsNoticeWith stores more settings in the same write: all or nothing.
func changeTermsNoticeWith(ctx context.Context, d *common.Deps, elev elevationCheck, more map[string]string, change func(termsnotice.State) (termsnotice.State, bool)) (termsnotice.State, error) {
	return termsnotice.Update(func(key string) (string, error) {
		v, _, err := d.Settings.Get(ctx, key)
		return v, err
	}, func(raw string) error {
		kv := map[string]string{termsnotice.KeyState: raw}
		maps.Copy(kv, more)
		return saveShopSettings(ctx, d, elev, kv)
	}, func() string { return termsNoticeStore(d) }, change)
}

// termsNoticeBusy: something is being sold on this till, by the same rule as
// the other busy checks (tillSaleBlocker: a payment, a basket or a resumed
// order, also one with only "add by hand" lines, a kiosk or a table order),
// or a tender waits for an answer. The page is never opened by itself then.
func termsNoticeBusy(d *common.Deps) bool {
	return d != nil && d.Engine != nil && (tillSaleBlocker(d) != "" || d.Engine.HasPendingTender())
}

func termsNoticeFlags(r *http.Request, d *common.Deps) termsnotice.Flags {
	return termsnotice.Flags{
		Manager: canPerform(d, r, "settings"),
		Demo:    d.Cfg != nil && d.Cfg.Demo,
		Busy:    termsNoticeBusy(d),
	}
}

func findTermsNotice(ns []termsnotice.Notice, id string) (termsnotice.Notice, bool) {
	for _, n := range ns {
		if n.ID == id {
			return n, true
		}
	}
	return termsnotice.Notice{}, false
}

// isoDay formats a YYYY-MM-DD day for the locale; the raw value when it does
// not parse.
func isoDay(day, locale string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return httpx.FormatDate(t, locale)
}

// termsNoticeView is the template data of one notice.
func termsNoticeView(n termsnotice.Notice, e termsnotice.Entry, locale string, now time.Time) map[string]any {
	lang, text := termsnotice.PickText(n, locale)
	told := termsnotice.ToldAt(n, e)
	if told.IsZero() {
		told = now
	}
	appliesFrom, lastDay := isoDay(n.EffectiveDate, locale), isoDay(termsnotice.LastDay(told), locale)
	v := map[string]any{
		"id": n.ID, "version": n.Version, "kind": n.Kind, "lang": lang,
		// The cloud's day is the shop's day. Until it answered, the dates
		// are this till's own and not final.
		"provisional": n.ToldAt == "",
		"title":       termsnotice.Fill(text.Title, appliesFrom, lastDay, n.URL),
		"blocks":      termsnotice.Blocks(termsnotice.Fill(text.Body, appliesFrom, lastDay, n.URL)),
		"appliesFrom": appliesFrom, "toldOn": isoDay(termsnotice.UKDay(told), locale), "lastDay": lastDay,
		"url": n.URL, "qr": template.URL(qrDataURI(n.URL, 220)),
		"acceptance": n.Kind == termsnotice.KindAcceptance,
		"read":       e.ReadAt != "" || n.ReadAt != "",
	}
	if e.ReadAt != "" {
		if t, err := time.Parse(time.RFC3339, e.ReadAt); err == nil {
			v["readLine"] = fmt.Sprintf(httpx.T(locale, "terms.notice.done_here"), httpx.FormatDate(t.Local(), locale))
		}
	} else if n.ReadAt != "" {
		if t, err := time.Parse(time.RFC3339, n.ReadAt); err == nil {
			v["readLine"] = fmt.Sprintf(httpx.T(locale, "terms.notice.done_elsewhere"), httpx.FormatDate(t.Local(), locale))
		}
	}
	return v
}

// refuseUnshownTermsNotice answers 400 when this till has stored no showing of
// the notice: a press or a "Later" without the page is not a shop that was
// told (ADR-0289).
func refuseUnshownTermsNotice(w http.ResponseWriter, r *http.Request, e termsnotice.Entry, id string) bool {
	if termsnotice.WasShown(e) {
		return false
	}
	common.LogAndLocalizedError(w, r, http.StatusBadRequest, "common.error.server", "terms_notice", fmt.Errorf("notice %q was never shown on this till", id))
	return true
}

// recordTermsShown stores that n was shown to the manager of r. Rendering the
// full text to a manager is what "the shop was told" means; the first time
// stays. It returns the record as it is afterwards.
func recordTermsShown(r *http.Request, d *common.Deps, posRepo *data.POSRepo, n termsnotice.Notice, prompt bool) termsnotice.State {
	ctx := r.Context()
	elev := elevationCheck{ActorID: settingsActorID(r)}
	role := ""
	if u, ok := auth.FromContext(ctx); ok {
		role = u.Role
	}
	var first bool
	st, err := changeTermsNotice(ctx, d, elev, func(cur termsnotice.State) (termsnotice.State, bool) {
		cur, first = termsnotice.Shown(cur, n, termsnotice.ShownInput{
			Now: termsNoticeNow(), Prompt: prompt, By: elev.ActorID, Role: role, Locale: httpx.RequestLocale(r), AppVersion: buildinfo.Version,
		})
		return cur, first || prompt
	})
	if err != nil {
		logging.L().Warnf("terms-notice: the showing was not stored: %v", err)
	} else if first {
		// What was shown, to whom and when: the till's own proof of the day the
		// shop was told. The person stays local.
		shown := st[n.ID]
		settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditShown, map[string]any{
			"notice_id": n.ID, "document": n.Document, "version": n.Version, "kind": n.Kind,
			"shown_at": shown.ShownAt, "locale": shown.ShownLocale, "role": shown.ShownRole,
			"app_version": shown.ShownAppVersion, "text_sha256": shown.TextSHA256, "from_build": shown.FromBuild,
		})
		if !enroll.Stopped(ctx, d.Settings) {
			requestOperatorCheckin(d, operatorCheckinWindow)
		}
	}
	return st
}

func registerTermsNotice(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("GET /terms-notice", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		if mustChooseTerms(ctx, d) { // the question has its own page, without "Later"
			http.Redirect(w, r, termsSignPath+"?next="+url.QueryEscape(r.URL.Query().Get("next")), http.StatusSeeOther)
			return
		}
		locale := httpx.RequestLocale(r)
		prompt := r.URL.Query().Get("prompt") == "1"
		next := safeTermsNoticeNext(r.URL.Query().Get("next"))
		now := termsNoticeNow()
		ns, st := loadTermsNotices(ctx, d)
		demo := d.Cfg != nil && d.Cfg.Demo

		// The notice asked for; else the oldest one nobody has read; else the
		// newest one (read: the page then shows when).
		n, ok := findTermsNotice(ns, r.URL.Query().Get("id"))
		if !ok {
			if open := termsnotice.Open(ns, st); len(open) > 0 {
				n, ok = open[0], true
			} else if len(ns) > 0 {
				n, ok = ns[len(ns)-1], true
			}
		}
		view := map[string]any{"next": next, "prompt": prompt, "none": !ok || demo}
		if ok && !demo {
			if !termsnotice.Settled(n, st[n.ID]) {
				st = recordTermsShown(r, d, posRepo, n, prompt)
			}
			if n.AcceptRequired { // answered: the page only says so
				view["ask"] = termsAskView(ctx, d, n, st[n.ID], locale)
			} else {
				view["notice"] = termsNoticeView(n, st[n.ID], locale, now)
			}
			view["more"] = len(termsnotice.Open(ns, st)) > 1
		}
		title := "terms.notice.title"
		if view["ask"] != nil {
			title = "terms.accept.title"
		}
		httpx.Render("ui/pages/terms_notice.html", map[string]any{
			"title":     httpx.T(locale, title),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"view":      view,
		})(w, r)
	})

	mux.HandleFunc("POST /api/terms-notice/read", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		ctx := r.Context()
		locale := httpx.RequestLocale(r)
		id, version := r.Form.Get("id"), r.Form.Get("version")
		ns, st := loadTermsNotices(ctx, d)
		n, ok := findTermsNotice(ns, id)
		// A page that shows a notice this till no longer holds, or another
		// version of it, is refused before anything is checked or stored.
		// Reading is no acceptance: an ask has its own button.
		if !ok || n.Version != version || n.AcceptRequired || (d.Cfg != nil && d.Cfg.Demo) {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "common.error.server", "terms_notice_read", fmt.Errorf("stale or unknown notice %q", id))
			return
		}
		if refuseUnshownTermsNotice(w, r, st[n.ID], n.ID) {
			return
		}
		next := safeTermsNoticeNext(r.Form.Get("next"))
		prompt := r.Form.Get("prompt") == "true"
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, termsnotice.PathRead, "#terms-notice-msg",
				httpx.T(locale, "elevation.summary.terms_notice"), []elevationHiddenField{
					{Name: "id", Value: id}, {Name: "version", Value: version},
					{Name: "next", Value: next}, {Name: "prompt", Value: r.Form.Get("prompt")},
				}, elev)
			return
		}
		by := elev.ActorID
		if elev.Outcome == elevated {
			by = elev.ApproverID
		}
		role := ""
		if u, ok := auth.FromContext(ctx); ok && elev.Outcome != elevated {
			role = u.Role
		}
		lang, _ := termsnotice.PickText(n, locale)
		first := false
		st, err := changeTermsNotice(ctx, d, elev, func(cur termsnotice.State) (termsnotice.State, bool) {
			cur, first = termsnotice.MarkRead(cur, n, termsnotice.ReadInput{
				Now: termsNoticeNow(), By: by, Role: role, Locale: lang, AppVersion: buildinfo.Version,
			})
			return cur, first
		})
		if err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		if first {
			settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditRead, map[string]any{
				"notice_id": n.ID, "document": n.Document, "version": n.Version, "kind": n.Kind,
				"locale": lang, "read_at": st[n.ID].ReadAt, "shown_at": st[n.ID].ShownAt,
			})
			// The receipt goes to the cloud on the next check-in; ask for
			// one now unless the shop stopped contact (ADR-0200).
			if !enroll.Stopped(ctx, d.Settings) {
				requestOperatorCheckin(d, operatorCheckinWindow)
			}
		}
		publishTermsNotices(ctx, d)
		if prompt && len(termsnotice.Open(ns, st)) == 0 {
			w.Header().Set("HX-Redirect", next)
		} else {
			w.Header().Set("HX-Refresh", "true") // show the "done" line, or the next notice
		}
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /api/terms-notice/later", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		if mustChooseTerms(ctx, d) { // nothing to put off
			w.Header().Set("HX-Redirect", termsSignPath)
			w.WriteHeader(http.StatusOK)
			return
		}
		next := safeTermsNoticeNext(r.Form.Get("next"))
		ns, st := loadTermsNotices(ctx, d)
		if n, ok := findTermsNotice(ns, r.Form.Get("id")); ok && !termsnotice.Settled(n, st[n.ID]) {
			if refuseUnshownTermsNotice(w, r, st[n.ID], n.ID) {
				return
			}
			elev := elevationCheck{ActorID: settingsActorID(r)}
			postponed := false
			st, err := changeTermsNotice(ctx, d, elev, func(cur termsnotice.State) (termsnotice.State, bool) {
				if termsnotice.Settled(n, cur[n.ID]) {
					return cur, false // settled in the same moment: nothing to postpone
				}
				cur, postponed = termsnotice.Later(cur, n, termsNoticeNow())
				return cur, postponed
			})
			if err != nil {
				if !respondSettingsSyncError(w, r, err) {
					http.Error(w, "could not save", http.StatusInternalServerError)
				}
				return
			}
			if postponed {
				settingsAudit(r, posRepo, elev, "settings", "terms.notice", termsnotice.AuditPostponed, map[string]any{
					"notice_id": n.ID, "version": n.Version, "later_count": st[n.ID].LaterCount,
				})
			}
		}
		w.Header().Set("HX-Redirect", next)
		w.WriteHeader(http.StatusOK)
	})
}
