package pages

import (
	"errors"
	"fmt"
	"github.com/universaltill/universal-till/internal/fiscal"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The hardware signing card's screens and wizard (design 2, ux.md). Every
// route here is denied in demo mode, main till only, owner only, and the
// secret-carrying POSTs additionally loopback only (design 2.1): a PIN or PUK
// never travels over the LAN, not even in LAN mode (ADR-0228).

// sdAckPhrase is the typed acknowledgement of screen W2 (ADR-0048 D3 style),
// in English: the fallback on screen and always accepted.
const sdAckPhrase = "NO RECOVERY"

// sdAckPhraseKey is the locale key of that phrase. The screen shows its
// translation and the server accepts what the screen shows (ut-docs#8416:
// before, a translated value was never shown and never accepted).
const sdAckPhraseKey = "fiscal.device.setup.warning.ack_phrase"

// sdAckShown is the phrase the warning screen prints: the locale's own text,
// or the English phrase when the locale has none (tr returns "" or the key)
// or has one too short to be a deliberate act (sdAckUsable).
func sdAckShown(tr func(key string) string) string {
	if tr == nil {
		return sdAckPhrase
	}
	v := strings.TrimSpace(tr(sdAckPhraseKey))
	if v == sdAckPhraseKey || !sdAckUsable(v) {
		return sdAckPhrase
	}
	return v
}

// sdAckMinLetters is the fewest letters a translated phrase needs. The phrase
// guards a set-up that cannot be undone, so a language pack must not be able
// to turn it into "OK" or "." (one keystroke): such a value is ignored and
// the English phrase is shown and required instead.
const sdAckMinLetters = 8

func sdAckUsable(v string) bool {
	letters := 0
	for _, r := range v {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	return letters >= sdAckMinLetters
}

// sdAckOK reports whether typed is the phrase shown on screen or the English
// one; spaces around it and letter case do not matter.
func sdAckOK(typed, shown string) bool {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return false
	}
	return strings.EqualFold(typed, strings.TrimSpace(shown)) || strings.EqualFold(typed, sdAckPhrase)
}

// sdAckFor is the phrase shown to this request's locale.
func sdAckFor(r *http.Request) string {
	locale := httpx.RequestLocale(r)
	return sdAckShown(func(key string) string { return httpx.T(locale, key) })
}

// readSecret converts a form value to a tse.Secret and removes it from the
// parsed forms, so no later reader (a template, a redirect, a log line, an
// error string) can see it. Callers call it in their first lines.
func readSecret(r *http.Request, name string) tse.Secret {
	_ = r.ParseForm()
	v := r.PostForm.Get(name)
	s := tse.SecretFromString(strings.TrimSpace(v))
	delete(r.PostForm, name)
	delete(r.Form, name)
	return s
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

// sdGate is the common gate of every hardware-card route. secret=true adds
// the loopback-only rule. It renders the refusal itself and returns the actor.
func sdGate(d *common.Deps, w http.ResponseWriter, r *http.Request, secret bool) (string, bool) {
	noStore(w)
	if !signingProviderFlagOn(d) || !signingProviderMarket(d) {
		httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
		return "", false
	}
	if secret && !isLoopbackAddr(r.RemoteAddr) {
		httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
		return "", false
	}
	if tseRequireMainTill(r.Context(), d) != nil {
		httpx.RenderError(w, r, http.StatusForbidden, "settings.fiscal_provider.hardware.needs_main_till", nil)
		return "", false
	}
	if !canPerform(d, r, fiscalProviderAction) {
		httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
		return "", false
	}
	if !hardwareProviderActive(r.Context(), d) {
		httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
		return "", false
	}
	u, _ := auth.FromContext(r.Context())
	return u.ID, true
}

func sdPage(d *common.Deps, r *http.Request, titleKey string, extra map[string]any) map[string]any {
	st := signingdevice.Default().Status()
	m := map[string]any{
		"title": httpx.T(httpx.RequestLocale(r), titleKey), "theme": d.ResolvedTheme(r), "menuItems": d.MenuSnapshot(),
		"state": string(st.State), "serial": st.Serial, "clientID": st.ClientID,
		"simulator": isSimulatorSerial(st.Serial), "warnings": st.Warnings, "macPermission": st.MacPermission, "ackPhrase": sdAckFor(r),
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// sdErrorKey maps a wizard/card error to its i18n key (ux.md section 7).
func sdErrorKey(err error, failures int) string {
	switch {
	case errors.Is(err, signingdevice.ErrNeedsSure):
		return "fiscal.device.setup.error.third_try_warning"
	case errors.Is(err, signingdevice.ErrBadPIN), errors.Is(err, signingdevice.ErrPINMismatch):
		return "fiscal.device.setup.admin_pin.mismatch"
	case errors.Is(err, signingdevice.ErrSamePIN):
		return "fiscal.device.unblock.same_pin"
	case errors.Is(err, signingdevice.ErrConfirmWrong):
		return "fiscal.device.setup.confirm.wrong"
	case errors.Is(err, signingdevice.ErrSelfTestNeeded):
		return "fiscal.device.setup.error.self_test_needed"
	case errors.Is(err, signingdevice.ErrOtherShop):
		return "fiscal.device.setup.check.other_shop"
	case errors.Is(err, signingdevice.ErrWriting):
		return "fiscal.device.setup.cancel.refused"
	}
	switch tse.KindOf(err) {
	case tse.KindNotAuthenticated:
		if failures >= 2 {
			return "fiscal.device.setup.error.pin_wrong_tries"
		}
		return "fiscal.device.setup.error.pin_wrong"
	case tse.KindPinBlocked:
		return "fiscal.device.setup.error.pin_blocked"
	case tse.KindDeviceNotFound, tse.KindDisconnected, tse.KindTransportFailure:
		return "fiscal.device.setup.error.card_removed"
	case tse.KindTimeout:
		return "fiscal.device.setup.error.timeout"
	}
	return "fiscal.device.setup.error.generic"
}

// sdHumanBytes writes a byte count in words a shop owner reads (decimal
// units, one decimal at most): 6442448896 -> "6.4 GB".
func sdHumanBytes(n uint64) string {
	const k = 1000.0
	f := float64(n)
	for _, u := range []string{"B", "KB", "MB", "GB"} {
		if f < k {
			if u == "B" {
				return fmt.Sprintf("%d B", n)
			}
			return fmt.Sprintf("%.1f %s", f, u)
		}
		f /= k
	}
	return fmt.Sprintf("%.1f TB", f)
}

func sdFailures(guard *signingdevice.PinGuard, u tse.UserID) int {
	if guard == nil || guard.Get == nil {
		return 0
	}
	return guard.Get(u)
}

func registerFiscalDeviceHardware(mux *http.ServeMux, d *common.Deps) {
	registerSimulatorControl(mux, d) // dev build only (tsesim); a no-op everywhere else
	// --- S3: status ---------------------------------------------------------
	mux.HandleFunc("GET /ui/fiscal/device", func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		if !signingProviderFlagOn(d) || !signingProviderMarket(d) {
			httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
			return
		}
		if !requirePage(d, w, r, "settings") {
			return
		}
		ctx := r.Context()
		st := signingdevice.Default().Status()
		owner := canPerform(d, r, fiscalProviderAction) && tseRequireMainTill(ctx, d) == nil && isLoopbackAddr(r.RemoteAddr)
		lastExport := sdGet(ctx, d, keySDLastExportAt)
		warn := map[signingdevice.Warning]bool{}
		for _, w := range st.Warnings {
			warn[w] = true
		}
		pct, days, exportDays := 0, 0, 0
		exportNever := lastExport == ""
		live, _ := fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d))
		if st.StorageTotal > 0 {
			pct = int(st.StorageAvail * 100 / st.StorageTotal)
		}
		if !st.CertEnd.IsZero() {
			days = int(time.Until(st.CertEnd).Hours() / 24)
		}
		if t, err := time.Parse(time.RFC3339, lastExport); err == nil {
			exportDays = int(time.Since(t).Hours() / 24)
		}
		httpx.Render("ui/pages/fiscal_hw_device.html", sdPage(d, r, "fiscal.device.title", map[string]any{
			"active":   hardwareProviderActive(ctx, d),
			"notReady": fiscalNotReady(ctx, d),
			// The link to the provider page shows only where that page answers.
			"providerPage": signingProviderAvailable(ctx, d),
			"owner":        owner,
			"storageUsed":  sdHumanBytes(st.StorageTotal - min(st.StorageAvail, st.StorageTotal)),
			"storageTot":   sdHumanBytes(st.StorageTotal),
			"hasStorage":   st.StorageTotal > 0,
			// Shadow mode with a card that is not set up: the sale goes through
			// unsigned and declares the gap (ADR-0044). Live mode refuses it
			// before tender instead, so the page must not say it goes through.
			"shadowUnsigned": !live && st.State == signingdevice.StateNeedsSetup,
			"certEnd":        fmtTime(st.CertEnd),
			"lastSync":       fmtTime(st.LastTimeSync),
			"lastExport":     lastExport,
			"warnNearlyFull": warn[signingdevice.WarnNearlyFull], "nearlyFullPercent": fmt.Sprintf("%d%%", pct),
			"warnCert": warn[signingdevice.WarnCertExpiring], "certDays": days,
			"warnExport": warn[signingdevice.WarnExportStale], "exportDays": exportDays, "exportNever": exportNever,
			"warnOffline": warn[signingdevice.WarnOfflineUnconfirmed],
			"pick":        signingdevice.Default().PickNeeded(),
			"canSign":     st.CanSignOffline,
			"msgKey":      httpx.QueryMsgKey(r),
		}))(w, r)
	})
	mux.HandleFunc("POST /api/fiscal/device/check", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sdGate(d, w, r, false); !ok {
			return
		}
		signingdevice.Default().Refresh(r.Context())
		http.Redirect(w, r, "/ui/fiscal/device", http.StatusSeeOther)
	})

	// --- wizard -------------------------------------------------------------
	wizard := func(w http.ResponseWriter, r *http.Request) (*signingdevice.Wizard, *signingdevice.PinGuard, string, bool) {
		actor, ok := sdGate(d, w, r, true)
		if !ok {
			return nil, nil, "", false
		}
		wz, g := sdWizardNow()
		if wz == nil {
			httpx.RenderError(w, r, http.StatusNotFound, "fiscaldevice.error.not_found", nil)
			return nil, nil, "", false
		}
		return wz, g, actor, true
	}
	owned := func(w http.ResponseWriter, r *http.Request, wz *signingdevice.Wizard, sid, actor string) bool {
		if sid == "" || wz.Owner(sid) != actor {
			httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
			return false
		}
		return true
	}
	fail := func(w http.ResponseWriter, r *http.Request, step string, extra map[string]any, err error, g *signingdevice.PinGuard, u tse.UserID) {
		n := sdFailures(g, u)
		extra["step"], extra["errorKey"], extra["failures"] = step, sdErrorKey(err, n), n
		extra["needsSure"] = errors.Is(err, signingdevice.ErrNeedsSure)
		extra["blocked"] = tse.KindOf(err) == tse.KindPinBlocked
		w.WriteHeader(http.StatusUnprocessableEntity)
		httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", extra))(w, r)
	}

	mux.HandleFunc("GET /ui/fiscal/device/setup", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sdGate(d, w, r, true); !ok {
			return
		}
		httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", map[string]any{"step": "warning"}))(w, r)
	})

	mux.HandleFunc("POST /api/fiscal/device/setup/start", func(w http.ResponseWriter, r *http.Request) {
		wz, g, actor, ok := wizard(w, r)
		if !ok {
			return
		}
		ack := sdAckOK(r.FormValue("ack"), sdAckFor(r))
		sid, chk, err := wz.Start(r.Context(), actor, ack)
		if err != nil {
			extra := map[string]any{}
			if errors.Is(err, signingdevice.ErrNotAcknowledged) {
				extra["errorKey"], extra["step"] = "fiscal.device.setup.warning.ack", "warning"
				w.WriteHeader(http.StatusUnprocessableEntity)
				httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", extra))(w, r)
				return
			}
			key := sdErrorKey(err, 0)
			if tse.KindOf(err) == tse.KindDeviceNotFound || errors.Is(err, signingdevice.ErrNotNeedsSetup) {
				key = "fiscal.device.setup.check.no_card"
			}
			extra["step"], extra["errorKey"], extra["failures"] = "warning", key, 0
			_ = g
			w.WriteHeader(http.StatusConflict)
			httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", extra))(w, r)
			return
		}
		step := "admin_pin"
		if chk.AlreadySetUp {
			step = "existing"
		}
		httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", map[string]any{"step": step, "sid": sid, "cardSerial": chk.Serial}))(w, r)
	})

	mux.HandleFunc("POST /api/fiscal/device/setup/pin", func(w http.ResponseWriter, r *http.Request) {
		pin, rep := readSecret(r, "admin_pin"), readSecret(r, "admin_pin2")
		defer pin.Zero()
		defer rep.Zero()
		wz, g, actor, ok := wizard(w, r)
		if !ok {
			return
		}
		sid := r.FormValue("sid")
		if !owned(w, r, wz, sid, actor) {
			return
		}
		if err := wz.SetAdminPIN(sid, pin, rep); err != nil {
			fail(w, r, "admin_pin", map[string]any{"sid": sid}, err, g, tse.UserAdmin)
			return
		}
		sh, err := wz.Sheet(sid)
		if err != nil {
			fail(w, r, "admin_pin", map[string]any{"sid": sid}, err, g, tse.UserAdmin)
			return
		}
		// The ONLY response that carries the codes: rendered here, no-store,
		// never a redirect, never stored (design 2.1).
		httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", map[string]any{
			"step": "record", "sid": sid, "sheet": sh, "cardSerial": sh.Serial,
			"adminPUK": groupDigits(sh.AdminPUK, 5), "timeAdminPUK": groupDigits(sh.TimeAdminPUK, 5), "timeAdminPIN": groupDigits(sh.TimeAdminPIN, 4),
			"date": sh.At.Format("2006-01-02"),
		}))(w, r)
	})

	mux.HandleFunc("POST /api/fiscal/device/setup/confirm", func(w http.ResponseWriter, r *http.Request) {
		a4, t4 := readSecret(r, "admin_last4"), readSecret(r, "time_admin_last4")
		defer a4.Zero()
		defer t4.Zero()
		wz, g, actor, ok := wizard(w, r)
		if !ok {
			return
		}
		sid := r.FormValue("sid")
		if !owned(w, r, wz, sid, actor) {
			return
		}
		if err := wz.Confirm(sid, string(a4.Reveal()), string(t4.Reveal())); err != nil {
			fail(w, r, "confirm", map[string]any{"sid": sid}, err, g, tse.UserAdmin)
			return
		}
		res, err := wz.Run(r.Context(), sid)
		if err != nil {
			fail(w, r, "resume", map[string]any{"resumeNote": true}, err, g, tse.UserAdmin)
			return
		}
		httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", map[string]any{
			"step": "done", "cardSerial": res.Serial, "selfTestUnavailable": res.SelfTestUnavailable, "clientID": res.ClientID,
		}))(w, r)
	})

	mux.HandleFunc("POST /api/fiscal/device/setup/cancel", func(w http.ResponseWriter, r *http.Request) {
		wz, _, actor, ok := wizard(w, r)
		if !ok {
			return
		}
		sid := r.FormValue("sid")
		if !owned(w, r, wz, sid, actor) {
			return
		}
		if err := wz.Cancel(sid); err != nil {
			httpx.RenderError(w, r, http.StatusConflict, sdErrorKey(err, 0), nil)
			return
		}
		http.Redirect(w, r, "/ui/fiscal/device", http.StatusSeeOther)
	})

	// W8/W9: resume after an interruption, or adopt a card that is already
	// set up. Everything is typed from the owner's written sheet.
	mux.HandleFunc("POST /api/fiscal/device/setup/resume", func(w http.ResponseWriter, r *http.Request) {
		in := signingdevice.ResumeInput{
			AdminPIN: readSecret(r, "admin_pin"), AdminPUK: readSecret(r, "admin_puk"),
			TimeAdminPUK: readSecret(r, "time_admin_puk"), TimeAdminPIN: readSecret(r, "time_admin_pin"),
		}
		in.Sure = r.FormValue("sure") == "1"
		wz, g, actor, ok := wizard(w, r)
		if !ok {
			in.AdminPIN.Zero()
			in.AdminPUK.Zero()
			in.TimeAdminPUK.Zero()
			in.TimeAdminPIN.Zero()
			return
		}
		res, err := wz.Resume(r.Context(), actor, in)
		in.AdminPIN.Zero()
		in.TimeAdminPIN.Zero()
		if err != nil {
			fail(w, r, "resume", map[string]any{"resumeNote": true}, err, g, tse.UserAdmin)
			return
		}
		httpx.Render("ui/pages/fiscal_hw_setup.html", sdPage(d, r, "fiscal.device.setup.title", map[string]any{
			"step": "done", "cardSerial": res.Serial, "selfTestUnavailable": res.SelfTestUnavailable, "clientID": res.ClientID,
		}))(w, r)
	})

	// --- U1: unblock ----------------------------------------------------------
	mux.HandleFunc("GET /ui/fiscal/device/unblock", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := sdGate(d, w, r, true); !ok {
			return
		}
		// pin_locked is always about the TimeAdmin PIN (the clock cannot be
		// set): preselect it, so its PUK is not spent against the Admin user.
		httpx.Render("ui/pages/fiscal_hw_unblock.html", sdPage(d, r, "fiscal.device.unblock.title", map[string]any{
			"timeAdminUser": signingdevice.Default().Status().State == signingdevice.StatePinLocked,
		}))(w, r)
	})
	mux.HandleFunc("POST /api/fiscal/device/unblock", func(w http.ResponseWriter, r *http.Request) {
		puk, np, np2 := readSecret(r, "puk"), readSecret(r, "new_pin"), readSecret(r, "new_pin2")
		defer np.Zero()
		defer np2.Zero()
		wz, g, _, ok := wizard(w, r)
		if !ok {
			puk.Zero()
			return
		}
		user := tse.UserAdmin
		if r.FormValue("user") == string(tse.UserTimeAdmin) {
			user = tse.UserTimeAdmin
		}
		err := wz.Unblock(r.Context(), user, puk, np, np2, r.FormValue("sure") == "1")
		if err != nil {
			n := sdFailures(g, user)
			key := sdErrorKey(err, n)
			w.WriteHeader(http.StatusUnprocessableEntity)
			httpx.Render("ui/pages/fiscal_hw_unblock.html", sdPage(d, r, "fiscal.device.unblock.title", map[string]any{
				"errorKey": key, "failures": n, "needsSure": errors.Is(err, signingdevice.ErrNeedsSure), "user": string(user),
				"timeAdminUser": user == tse.UserTimeAdmin,
			}))(w, r)
			return
		}
		httpx.Render("ui/pages/fiscal_hw_unblock.html", sdPage(d, r, "fiscal.device.unblock.title", map[string]any{"done": true}))(w, r)
	})

	registerFiscalDeviceExport(mux, d)
}

// groupDigits spaces a digit string for reading (PUK 5-5, PIN 4-4).
func groupDigits(s string, n int) string {
	var b strings.Builder
	for i, c := range s {
		if i > 0 && i%n == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(c)
	}
	return b.String()
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}
