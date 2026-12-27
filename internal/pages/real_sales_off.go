package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// realSalesOffApprover: ADR-0241 point 6, real sales go off only with the
// owner's PIN, typed for this question, whoever is signed in. It returns who
// approved ("" when the change is another one); ok is false when it has already
// answered with the PIN dialog or an error.
func realSalesOffApprover(w http.ResponseWriter, r *http.Request, d *common.Deps, key, logicalKey, storageKey, value string) (approver string, ok bool) {
	if logicalKey != fiscal.KeySystemOfRecord || formFlagTruthy(value) || !signingProviderMarket(d) {
		return "", true
	}
	prev, _, err := d.Settings.Get(r.Context(), storageKey)
	if err != nil {
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings", err) // page-error:allow /api/ route
		return "", false
	}
	if !formFlagTruthy(prev) {
		return "", true
	}
	pin := r.Form.Get("override_pin")
	id, code, _, perr := ownerPINCheck(d, r, pin)
	if code == 0 {
		return id, true
	}
	if perr == nil && pin != "" {
		perr = errApproverInsufficientRole
	}
	renderElevationPromptMode(w, r, "/api/settings/upsert", "#settings-upsert-msg",
		httpx.T(httpx.ResolveLocale(w, r), "elevation.summary.real_sales_off"),
		[]elevationHiddenField{{Name: "key", Value: key}, {Name: "value", Value: value}},
		elevationCheck{Outcome: needsElevation, ActorID: getSessionUserID(r), Err: perr}, true)
	return "", false
}
