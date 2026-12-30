package pages

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// registerAuth wires the PIN login flow (docs: architecture/pos-auth.md):
// the /login keypad (with one-time first-boot admin setup), session
// create/revoke, and the nav operator chip.
func setSessionCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// sanitizeLoginNext allow-lists the login flow's post-auth destination —
// it must never echo an arbitrary redirect target back from client input
// (open-redirect risk). "kiosk" is the only recognized value today: the
// self-order kiosk's exit-with-PIN link (ut-docs#208) needs a destination
// other than "/", since "/" itself redirects right back to /self-order for
// every session while display.mode=self_order (see registerIndex) — that
// redirect exists for anonymous customers, but it also caught out a
// manager arriving via /login for the exact same reason, silently looping
// them back into the kiosk instead of ever reaching settings.
func sanitizeLoginNext(v string) string {
	if v == "kiosk" {
		return "kiosk"
	}
	return ""
}

// kioskUserID is the seeded self-order kiosk user (migration 001). Signing
// in with its PIN switches the till into self-order mode (ut-docs#3136).
const kioskUserID = "kiosk"

// inSelfOrderMode reports whether this till is currently a self-order kiosk
// (display.mode=self_order). A read error counts as "no": the login itself
// must still work.
func inSelfOrderMode(ctx context.Context, d *common.Deps) bool {
	if d.Settings == nil {
		return false
	}
	mode, _, err := d.Settings.Get(ctx, "display.mode")
	return err == nil && mode == "self_order"
}

// kioskMaintenanceTill reports whether this till is a satellite running as
// its self-order kiosk (ut-docs#4307) while the ADR-0251 switch
// (modeAnyRoleSetting) is off. Then a satellite can only ever be a kiosk,
// so a staff session here is a maintenance visit: signing in keeps the
// kiosk, and locking (the Lock button or the idle auto-lock) hands the
// screen back to customers via "/" — the anonymous-root seam sends it on to
// /self-order, where the Android app pins again — instead of stranding it
// on the staff keypad. With the switch on it is always false: a satellite
// leaves kiosk mode like any other till.
func kioskMaintenanceTill(ctx context.Context, d *common.Deps) bool {
	return inSelfOrderMode(ctx, d) && displayModeRoleRefusal(ctx, d, ownTillRole(ctx, d), "register") != ""
}

// lockDestination is where a locked session's screen goes: the keypad, or
// the kiosk on a satellite in maintenance (kioskMaintenanceTill).
func lockDestination(ctx context.Context, d *common.Deps) string {
	if kioskMaintenanceTill(ctx, d) {
		return "/"
	}
	return "/login"
}

// loginDestination maps a sanitized "next" to the actual redirect target.
func loginDestination(next string) string {
	if next == "kiosk" {
		return "/settings"
	}
	return "/"
}

func registerAuth(mux *http.ServeMux, d *common.Deps, svc *auth.Service) {
	posRepo := data.NewPOSRepo(d.Db)

	renderLogin := func(w http.ResponseWriter, r *http.Request, errKey, next string) {
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil {
			// ut-docs#1718: this used to answer with a bare
			// http.Error(w, "auth unavailable", 500), which replaces the
			// WebView's entire document with untranslated plain text and no
			// way back. On a pinned kiosk that is a locked-up till — and it
			// is precisely what the product owner saw twice in one day, a
			// white screen reading "auth unavailable", when a poisoned
			// SQLite connection made this very query fail. The keypad is the
			// LAST screen that should become a dead end: it is the only way
			// back into the till.
			//
			// httpx.RenderError is not the tool here — login.html is a
			// standalone <!DOCTYPE html> document, exactly the case that
			// function's own doc comment excludes, because it assumes the
			// operator base layout. The template already renders .errKey, so
			// the honest fix is to reuse it and still draw the page.
			//
			// firstBoot defaults to false deliberately: we could not prove
			// this is a fresh till, and offering the one-time admin-setup
			// form to someone on a configured one would be worse than
			// showing the normal keypad with an explanation above it.
			// Status is the 200 we actually send, not the 500 this used
			// to be: the operator gets a real, usable page. The error
			// itself is never silently swallowed — it is logged here in
			// httpx.RenderError's exact "[page-error] METHOD PATH STATUS"
			// shape so the whole class stays greppable.
			logging.L().Errorf("[page-error] %s %s %d: first-boot check failed: %v",
				r.Method, logging.MaskPath(r.URL.Path), http.StatusOK, err)
			errKey, firstBoot = "auth.error.unavailable", false
		}
		data := map[string]any{
			"firstBoot": firstBoot,
			"errKey":    errKey,
			"next":      next,
		}
		// The kiosk exit's own back-out and idle-reset: without these, one
		// stray tap into the PIN pad — easy on an unattended touchscreen —
		// strands the terminal indefinitely, since /login itself has no
		// exit/idle mechanism of its own (ut-docs#208 review finding).
		if next == "kiosk" {
			data["kioskIdleResetSecs"] = d.CurrentState().KioskIdleResetSeconds
		}
		// ut-docs#3116: the first-boot form keeps a typed shop name across a
		// PIN error, like the wizard; a refused name is not echoed back.
		if firstBoot && r.Method == http.MethodPost && errKey != keyStoreNameRequired && errKey != keyStoreNameInvalidChars {
			data["storeName"] = strings.TrimSpace(r.PostFormValue("store_name"))
		}
		httpx.RenderPartial("ui/pages/login.html", data)(w, r)
	}

	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		next := sanitizeLoginNext(r.URL.Query().Get("next"))
		// next=="kiosk" is the self-order kiosk's public-facing, PIN-gated
		// exit link (ut-docs#208) — it must always demand a fresh PIN, even
		// when the browser already carries a valid session cookie
		// (ut-docs#1253). Switching a till INTO self-order mode now revokes
		// the acting browser's own session (ut-docs#1259), but that's a
		// single-cookie revoke, not a device-wide logout: any OTHER live
		// session on the same till — a manager still signed in on a second
		// device, or an operator who never switched the mode themselves —
		// keeps working exactly as before (TestSelfOrderModeRedirectsEvery
		// Session). So without this exclusion the "already authenticated,
		// skip the form" shortcut below — meant for a plain register
		// re-visiting /login — applied identically here, and any customer
		// who found this URL while such a session was still alive walked
		// straight into Settings with no PIN prompt at all.
		if next != "kiosk" {
			// ResolveNoTouch (ut-docs#2901): the idle auto-lock's own
			// timer navigates here, and that is not activity — touching
			// the session would bounce an idle till straight back to "/"
			// instead of letting the server revoke it.
			if c, err := r.Cookie(auth.CookieName); err == nil {
				if _, ok := svc.ResolveNoTouch(r.Context(), c.Value); ok {
					http.Redirect(w, r, loginDestination(next), http.StatusSeeOther)
					return
				}
			}
		}
		// A brand-new till goes through the guided wizard instead of the
		// bare PIN form (docs repo: architecture/zero-touch-setup.md).
		if firstBoot, err := svc.NeedsFirstBoot(r.Context()); err == nil && firstBoot {
			http.Redirect(w, r, "/setup", http.StatusSeeOther)
			return
		}
		renderLogin(w, r, "", next)
	})

	// ut-docs#1718, found by independent review: the GET path above was not
	// the only dead end, and not even the likeliest one. login.html posts
	// both routes below as a PLAIN <form method="post"> — no htmx, no fetch —
	// so a bare http.Error here replaces the entire WebView document exactly
	// as it did on GET. That is what happens when the operator actually taps
	// their PIN and submits, which is precisely what the product owner did
	// before reporting a white screen.
	//
	// guard-page-http-error.sh does not catch these because it excludes
	// /api/ routes as htmx fragments. That exemption is right for every
	// other /api/ route in this codebase and wrong for exactly these two,
	// which answer a full-page navigation.
	//
	// Rendering the keypad back with an explanation is the same treatment
	// the invalid-PIN and locked-out branches already get, so this follows
	// the surrounding code rather than inventing a path.
	loginUnavailable := func(w http.ResponseWriter, r *http.Request, next string, err error) {
		logging.L().Errorf("[page-error] %s %s %d: %v", r.Method, logging.MaskPath(r.URL.Path), http.StatusOK, err)
		renderLogin(w, r, "auth.error.unavailable", next)
	}

	mux.HandleFunc("POST /api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		pin := r.PostFormValue("pin")
		next := sanitizeLoginNext(r.PostFormValue("next"))
		user, token, err := svc.Login(r.Context(), pin)
		now := time.Now().UTC().Format(time.RFC3339)
		switch {
		case errors.Is(err, auth.ErrLockedOut):
			_ = posRepo.InsertAudit(r.Context(), nil, "", "user", "-", "login_locked_out", nil, now, "")
			renderLogin(w, r, "auth.error.locked", next)
			return
		case errors.Is(err, auth.ErrInvalidPIN):
			_ = posRepo.InsertAudit(r.Context(), nil, "", "user", "-", "login_failed", nil, now, "")
			renderLogin(w, r, "auth.error.invalid", next)
			return
		case err != nil:
			loginUnavailable(w, r, next, err)
			return
		}
		_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "user", user.ID, "login", nil, now, "")

		// ut-docs#3136: the device mode follows who signs in. The seeded
		// kiosk user's PIN turns this till into the self-order kiosk —
		// persisted exactly like the Settings switch, so a reboot comes back
		// as a kiosk, and the Android app pins the screen on /self-order.
		// The kiosk user never holds a session: the screen is about to face
		// customers, so its new token and any staff session this browser
		// still carried are revoked, as the Settings switch does (#1259).
		if user.ID == kioskUserID {
			// ut-docs#4295: on an additional joined till, becoming a kiosk
			// means becoming a satellite, which only Settings → Device
			// profile does (it asks first and tells the main till). Refuse
			// with that pointer and change nothing — the kiosk user still
			// never keeps its session, and the browser's staff session is
			// left alone because the screen is not turning customer-facing.
			if displayModeRoleRefusal(r.Context(), d, ownTillRole(r.Context(), d), "self_order") != "" {
				svc.Logout(r.Context(), token)
				role := ownTillRole(r.Context(), d)
				logging.L().Infof("kiosk PIN sign-in refused on a %s till (use Settings → Device profile)", role)
				_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "settings", "display.mode", "kiosk_mode_refused",
					map[string]any{"mode": "self_order", "till_role": role}, now, "")
				renderLogin(w, r, "settings.display.additional_kiosk_use_profile", next)
				return
			}
			svc.Logout(r.Context(), token)
			if c, err := r.Cookie(auth.CookieName); err == nil {
				svc.Logout(r.Context(), c.Value)
			}
			setSessionCookie(w, "", -1)
			if err := applyDisplayMode(r.Context(), d, "self_order"); err != nil {
				loginUnavailable(w, r, next, err)
				return
			}
			_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "settings", "display.mode", "kiosk_mode_entered",
				map[string]any{"mode": "self_order"}, now, "")
			http.Redirect(w, r, "/self-order", http.StatusSeeOther)
			return
		}
		dest := loginDestination(next)
		// A manager's PIN entered through the kiosk's own lock link
		// (next=kiosk — the only login reachable from the kiosk screen) puts
		// a self-order till back into normal till mode and lands on the sale
		// screen; any other PIN there is refused (ut-docs#8613). A plain /login from another browser on the LAN (a manager
		// checking reports from a phone) leaves the kiosk alone; back-office
		// and register tills keep their mode.
		//
		// ut-docs#4307, while the ADR-0251 switch is off: a satellite can
		// only be a kiosk (till_role.go), so there the sign-in is a
		// maintenance one instead — the till stays in
		// self-order mode and the manager lands on Settings (dest is already
		// /settings for next=kiosk), where Status and the lock are reachable
		// like on every operator page. Refusing everyone would lock staff
		// out of the satellite: "/" sends every session back to the kiosk.
		// Someone who can't open Settings (a cashier, ut-docs#3079) has
		// nothing to do on a satellite, so they get the satellite pointer
		// and no session, like the refused kiosk sign-in above.
		if next == "kiosk" && inSelfOrderMode(r.Context(), d) {
			if kioskMaintenanceTill(r.Context(), d) {
				role := ownTillRole(r.Context(), d)
				ok, err := svc.Can(r.Context(), user, "settings")
				if err != nil {
					svc.Logout(r.Context(), token)
					loginUnavailable(w, r, next, err)
					return
				}
				if !ok {
					svc.Logout(r.Context(), token)
					_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "settings", "display.mode", "kiosk_mode_refused",
						map[string]any{"mode": "register", "till_role": role}, now, "")
					renderLogin(w, r, displayModeRoleRefusal(r.Context(), d, role, "register"), next)
					return
				}
				_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "settings", "display.mode", "kiosk_maintenance_sign_in",
					map[string]any{"mode": "self_order", "till_role": role}, now, "")
				setSessionCookie(w, token, int(auth.SessionTTL.Seconds()))
				http.Redirect(w, r, dest, http.StatusSeeOther)
				return
			}
			// ut-docs#8613, ADR-0251 section 2: the kiosk is left only behind
			// the lock icon AND a manager PIN (the same `settings` permission
			// the Device profile switch and the maintenance path above ask
			// for). Anyone else gets the keypad back with the reason and no
			// session: the screen still faces customers.
			ok, err := svc.Can(r.Context(), user, "settings")
			if err != nil {
				svc.Logout(r.Context(), token)
				loginUnavailable(w, r, next, err)
				return
			}
			if !ok {
				svc.Logout(r.Context(), token)
				_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "settings", "display.mode", "kiosk_exit_refused",
					map[string]any{"mode": "register", "reason": "not_a_manager"}, now, "")
				renderLogin(w, r, "auth.error.kiosk_exit_manager_only", next)
				return
			}
			if err := applyDisplayMode(r.Context(), d, "register"); err != nil {
				svc.Logout(r.Context(), token)
				loginUnavailable(w, r, next, err)
				return
			}
			_ = posRepo.InsertAudit(r.Context(), nil, user.ID, "settings", "display.mode", "kiosk_mode_exited",
				map[string]any{"mode": "register"}, now, "")
			dest = "/"
		}
		if next != "kiosk" {
			dest = termsNoticeAfterSignIn(r.Context(), d, svc, user, dest)
		}
		setSessionCookie(w, token, int(auth.SessionTTL.Seconds()))
		http.Redirect(w, r, dest, http.StatusSeeOther)
	})

	// One-time first-boot: set the seeded admin's PIN and sign in. Refuses
	// to run once any operator can log in.
	mux.HandleFunc("POST /api/auth/setup", func(w http.ResponseWriter, r *http.Request) {
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		pin, pin2 := r.PostFormValue("pin"), r.PostFormValue("pin_confirm")
		if auth.ValidatePINFormat(pin) != nil {
			renderLogin(w, r, "auth.error.pin_format", "")
			return
		}
		if pin != pin2 {
			renderLogin(w, r, "auth.error.pin_mismatch", "")
			return
		}
		// ut-docs#3116: name the shop here too, never finishing first boot
		// on migration 001's seeded "My Store" — the wizard's rule (#3096).
		// Checked before any write, so a refusal saves nothing.
		storeName, storeErrKey := firstBootStoreName(r, r.PostFormValue("store_name"))
		if storeErrKey != "" {
			renderLogin(w, r, storeErrKey, "")
			return
		}
		// ut-docs#4391: an optional till name, the wizard's rule
		// (validateTillName). Absent: unchanged (the name-shop gate asks
		// later); present but invalid: refused, nothing saved.
		tillName := ""
		if _, sent := r.PostForm["till_name"]; sent {
			tn, err := validateTillName(r.PostFormValue("till_name"))
			if err != nil {
				renderLogin(w, r, keyTillNameRequired, "")
				return
			}
			tillName = tn
		}
		// ut-docs#7717 (ADR-0238 d1): an optional town or city, the
		// wizard's rule (config.NormalizePlaceName). Absent: unchanged (the
		// name-shop gate asks a manager later); present but refused: the
		// whole setup is refused, nothing saved.
		city := ""
		if _, sent := r.PostForm["city"]; sent {
			c, err := config.NormalizePlaceName(r.PostFormValue("city"))
			if err != nil {
				renderLogin(w, r, cityErrKey(err), "")
				return
			}
			city = c
		}
		hash, err := auth.HashPIN(pin)
		if err != nil {
			renderLogin(w, r, "auth.error.pin_format", "")
			return
		}
		// A fresh till needs a real usable register the moment this bare
		// fallback completes first boot too — same gap and fix as the
		// guided wizard (ut-docs#429).
		if _, err := posRepo.EnsureRegister(r.Context()); err != nil {
			loginUnavailable(w, r, "", err)
			return
		}

		// The seeded 'system' user stays a service identity; first boot
		// creates (or reuses) a real admin operator.
		adminID, err := ensureFirstBootAdmin(r, svc)
		if err != nil {
			loginUnavailable(w, r, "", err)
			return
		}
		if err := svc.Repo().SetUserPIN(r.Context(), adminID, hash); err != nil {
			loginUnavailable(w, r, "", err)
			return
		}
		// settings-write:allow first boot runs before this till follows a main till (as setup_page.go)
		if err := d.Settings.Set(r.Context(), "store.name", storeName); err != nil {
			loginUnavailable(w, r, "", err)
			return
		}
		if tillName != "" {
			// settings-write:allow first boot runs before this till follows a main till (as setup_page.go)
			if err := d.Settings.Set(r.Context(), "till.name", tillName); err != nil {
				loginUnavailable(w, r, "", err)
				return
			}
		}
		if city != "" {
			// settings-write:allow first boot runs before this till follows a main till (as setup_page.go)
			if err := d.Settings.Set(r.Context(), shopdetails.KeyCity, city); err != nil {
				loginUnavailable(w, r, "", err)
				return
			}
		}
		token, err := svc.CreateSession(r.Context(), adminID)
		if err != nil {
			loginUnavailable(w, r, "", err)
			return
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_ = posRepo.InsertAudit(r.Context(), nil, adminID, "user", adminID, "first_boot_setup", nil, now, "")
		finishSetupWindowMode(r.Context(), d)
		setSessionCookie(w, token, int(auth.SessionTTL.Seconds()))
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})

	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(auth.CookieName); err == nil {
			if u, ok := svc.Resolve(r.Context(), c.Value); ok {
				now := time.Now().UTC().Format(time.RFC3339)
				_ = posRepo.InsertAudit(r.Context(), nil, u.ID, "user", u.ID, "logout", nil, now, "")
			}
			svc.Logout(r.Context(), c.Value)
		}
		setSessionCookie(w, "", -1)
		// HTMX lock button and plain forms both land on the keypad — or, on
		// a satellite kiosk in maintenance, back on the kiosk (ut-docs#4307).
		dest := lockDestination(r.Context(), d)
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", dest)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
	})

	// ut-docs#3005: the idle auto-lock's own timer (app.js) posts here before
	// it navigates to /login. The server's idle check trails the client after
	// a page load (that load's own requests touch the session), so without
	// this GET /login found the session "fresh", bounced back to "/", and the
	// till reloaded every 10 minutes without ever locking. POST only: a GET
	// (an <img src> on any page) must never lock a till, and the session
	// cookie is SameSite=Lax, so a cross-site form can't send it. Revokes
	// only the caller's session and records it as an idle lock.
	mux.HandleFunc("POST /api/auth/idle-lock", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(auth.CookieName); err == nil && !svc.IdleLock(r.Context(), c.Value) {
			// ut-docs#8740: this session's own tender is still waiting for the
			// card machine in another window. Nothing is locked and the cookie
			// stays; this window reloads at the start.
			w.Header().Set("X-UT-Lock-To", "/")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		setSessionCookie(w, "", -1)
		// ut-docs#4307: tells app.js's timer where to go instead of /login
		// (only ever "/"; the client ignores anything else).
		if dest := lockDestination(r.Context(), d); dest != "/login" {
			w.Header().Set("X-UT-Lock-To", dest)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Self-service PIN change (pos-auth follow-up): any operator, own PIN
	// only; wrong current PIN counts against the shared device lockout;
	// success revokes the user's sessions → sign back in with the new PIN.
	mux.HandleFunc("GET /pin", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.FromContext(r.Context()); !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		httpx.Render("ui/pages/pin.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.change_pin"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"errKey":    httpx.QueryErrKey(r),
		})(w, r)
	})

	// NOT under /api/auth/ — that prefix is middleware-exempt for the login
	// flow, and this endpoint needs the authenticated operator in context.
	mux.HandleFunc("POST /api/pin/change", func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.FromContext(r.Context())
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		newPIN := r.PostFormValue("new_pin")
		if newPIN != r.PostFormValue("new_pin2") {
			http.Redirect(w, r, "/pin?err=auth.error.pin_mismatch", http.StatusSeeOther)
			return
		}
		// ut-docs#7600: at most pinChangeDailyCap changes (or "taken"
		// refusals) per user per rolling 24 hours, checked before the service
		// so a refused request never learns whether a PIN is taken. A failed
		// read refuses too.
		if n, cerr := posRepo.CountPINChangesSince(r.Context(), u.ID, time.Now().Add(-24*time.Hour)); cerr != nil || n >= pinChangeDailyCap {
			http.Redirect(w, r, "/pin?err=auth.error.pin_change_limit", http.StatusSeeOther)
			return
		}
		// ADR-0115 §1: on a till that follows a main till the current PIN
		// is still verified here (lockout accounting unchanged), but the
		// new hash is written through to the main till and mirrored from
		// its answer instead of the local SetUserPIN. Any failure refuses
		// with no local write.
		currentPIN := r.PostFormValue("current_pin")
		var persist func(ctx context.Context, hash string) error
		if tillFollowsMain(r.Context(), d) {
			persist = func(ctx context.Context, hash string) error {
				_, err := userWriteThroughPIN(ctx, d, svc.Repo(), syncUserApplyRequest{Op: "set_pin", UserID: u.ID, PinHash: hash, ActorID: u.ID, ActorPIN: currentPIN}, newPIN)
				return err
			}
		}
		err := svc.ChangeOwnPINVia(r.Context(), u.ID, currentPIN, newPIN, persist)
		now := time.Now().UTC().Format(time.RFC3339)
		var syncErr *errUserSync
		switch {
		case errors.As(err, &syncErr) && userSyncForbidden(err):
			// The main till refused this staffer (e.g. deactivated there).
			http.Error(w, "forbidden by the main till", http.StatusForbidden)
			return
		case errors.As(err, &syncErr):
			http.Redirect(w, r, "/pin?err="+userSyncErrorKey(err), http.StatusSeeOther)
			return
		case errors.Is(err, auth.ErrLockedOut):
			_ = posRepo.InsertAudit(r.Context(), nil, u.ID, "user", u.ID, "pin_change_locked_out", nil, now, "")
			http.Redirect(w, r, "/pin?err=auth.error.locked", http.StatusSeeOther)
			return
		case errors.Is(err, auth.ErrInvalidPIN):
			_ = posRepo.InsertAudit(r.Context(), nil, u.ID, "user", u.ID, "pin_change_failed", nil, now, "")
			http.Redirect(w, r, "/pin?err=auth.error.invalid", http.StatusSeeOther)
			return
		case errors.Is(err, auth.ErrPINTaken):
			_ = posRepo.InsertAudit(r.Context(), nil, u.ID, "user", u.ID, "pin_change_taken", nil, now, "")
			http.Redirect(w, r, "/pin?err=users.error.pin_taken", http.StatusSeeOther)
			return
		case err != nil:
			http.Redirect(w, r, "/pin?err=auth.error.pin_format", http.StatusSeeOther)
			return
		}
		_ = posRepo.InsertAudit(r.Context(), nil, u.ID, "user", u.ID, "pin_changed", nil, now, "")
		d.NudgeUserChange(r.Context())
		setSessionCookie(w, "", -1)
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})

	// Operator chip in the nav: shows who is signed in + the Lock button.
	mux.HandleFunc("GET /ui/session-chip", func(w http.ResponseWriter, r *http.Request) {
		u, ok := auth.FromContext(r.Context())
		if !ok {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderPartial("ui/partials/session_chip.html", map[string]any{
			"name":      u.DisplayName,
			"isManager": u.IsManager(),
			// ut-docs#3440: the "My display" link follows the grant, not the role.
			"personalDisplay": canPerform(d, r, personalDisplayAction),
			// A demo till denies the Power panel's routes: no button.
			"power": d.Cfg == nil || !d.Cfg.Demo,
		})(w, r)
	})
}

// ensureFirstBootAdmin returns the operator to attach the first-boot PIN to:
// an existing active non-system admin, else any dormant 'admin' user
// (reactivated — its username would collide on create), else a fresh one.
func ensureFirstBootAdmin(r *http.Request, svc *auth.Service) (string, error) {
	users, err := svc.Repo().ListUsers(r.Context())
	if err != nil {
		return "", err
	}
	for _, u := range users {
		if u.Role == "admin" && u.IsActive && u.ID != "system" {
			return u.ID, nil
		}
	}
	for _, u := range users {
		if u.Username == "admin" && u.ID != "system" {
			if err := svc.Repo().SetUserActive(r.Context(), u.ID, true); err != nil {
				return "", err
			}
			return u.ID, nil
		}
	}
	return svc.Repo().CreateUser(r.Context(), "admin", "Administrator", "admin")
}

// pinChangeDailyCap is how many PIN changes (processed or refused as "taken")
// one user may have in a rolling 24 hours (ut-docs#7600). No real workflow
// changes one person's PIN more than a couple of times a day.
const pinChangeDailyCap = 5
