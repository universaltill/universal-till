package pages

import (
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// registerFiscalSigningSwitch wires the owner's manual signing on/off switch
// (fiscal_sign_breaker.go). Same gates as the provider change next to it: the
// page's own availability (signingProviderAvailable), main till only (the setting is shop-wide and the
// main till is authoritative, ADR-0226), the owner role and the owner's PIN.
// Switching OFF makes every sale complete unsigned and declared; switching ON
// also closes an open breaker, so the next sale asks the signer again.
func registerFiscalSigningSwitch(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/fiscal-provider/signing", func(w http.ResponseWriter, r *http.Request) {
		if !ownPagePost(w, r) {
			return
		}
		if !signingProviderAvailable(r.Context(), d) {
			fiscalProviderUnavailable(w, r)
			return
		}
		if !requireSetupAdmin(w, r) {
			return
		}
		ctx := r.Context()
		if tillFollowsMain(ctx, d) {
			httpx.RenderError(w, r, http.StatusConflict, "settings.fiscal_provider.satellite_readonly", nil)
			return
		}
		if !canPerform(d, r, fiscalProviderAction) {
			httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
			return
		}
		state := strings.TrimSpace(r.FormValue("state"))
		pin := r.FormValue("owner_pin")
		delete(r.PostForm, "owner_pin")
		delete(r.Form, "owner_pin")
		if state != "on" && state != "off" {
			httpx.RenderError(w, r, http.StatusBadRequest, "fiscaldevice.error.server", nil)
			return
		}
		actor, ok := sdOwnerPIN(d, w, r, pin)
		if !ok {
			return
		}
		value, msg := "", "settings.fiscal_provider.signing_on"
		if state == "off" {
			value, msg = fiscalSigningSwitchOff, "settings.fiscal_provider.signing_off"
		}
		if err := sdSet(ctx, d, map[string]string{fiscalSigningSwitchKey: value}); err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "fiscaldevice.error.server", err)
			return
		}
		if state == "on" {
			fiscalBreakerFor(d).reset()
			recordSigningOutageClose(d)
		} else {
			recordSigningOutageOpen(d, signingOutageReasonSwitch)
		}
		sdAudit(ctx, d, actor, "signing", "switched_"+state, map[string]any{"state": state})
		http.Redirect(w, r, "/ui/settings/fiscal-provider?msg="+msg, http.StatusSeeOther)
	})
}
