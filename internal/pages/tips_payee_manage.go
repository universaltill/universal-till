package pages

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Remove payee and Correct name (ut-docs#7306, ADR-0063 amendment 1,
// "Retention, correction and erasure of a payee"). Core actions on the tips tab
// of the main (or only) till: permission user_management, same-origin only,
// audited with ids only (never a name). A till that follows a main till refuses
// Correct (users is a shop-wide table the main till owns, ADR-0115) and runs
// Remove only on a retired local row the main till does not carry.

// payeeManageGuard runs the checks every payee management write shares and
// reports whether the handler may continue.
func payeeManageGuard(d *common.Deps, w http.ResponseWriter, r *http.Request) bool {
	if !sameOriginRequest(r) {
		common.LocalizedError(w, r, http.StatusForbidden, "reports.tips.payee_cross_origin")
		return false
	}
	if !canPerform(d, r, "user_management") {
		common.LocalizedError(w, r, http.StatusForbidden, "reports.tips.payee_manage_forbidden")
		return false
	}
	return true
}

// payeeManageFollowerRefusal answers 409 on a till that follows a main till.
// Correct name never runs there (the main till's row is the source); Remove
// runs only on a retired local row the last bundle apply marked as absent from
// the main till's bundle (payee_kept_local), because payouts are per till (ADR-0063 amendment 1). It reports whether the
// request was refused.
func payeeManageFollowerRefusal(d *common.Deps, authRepo *data.AuthRepo, w http.ResponseWriter, r *http.Request, id string, removeOnly bool) bool {
	if !tillFollowsMain(r.Context(), d) {
		return false
	}
	if removeOnly {
		u, found, err := authRepo.GetUser(r.Context(), id)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.tips.payee_manage_failed", "tips_payee_remove", err)
			return true
		}
		if !found || u.Role != data.PayeeRole {
			common.LocalizedError(w, r, http.StatusNotFound, "reports.tips.payee_manage_gone")
			return true
		}
		kept, err := authRepo.PayeeKeptLocal(r.Context(), id)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.tips.payee_manage_failed", "tips_payee_remove", err)
			return true
		}
		if data.IsRetiredPayee(u) && kept {
			return false // a retired row the bundle does not carry: this till's own
		}
	}
	common.LocalizedError(w, r, http.StatusConflict, "reports.tips.payee_manage_primary")
	return true
}

func payeeManageError(w http.ResponseWriter, r *http.Request, err error, op string) {
	switch {
	case errors.Is(err, data.ErrPayeeNotFound):
		common.LocalizedError(w, r, http.StatusNotFound, "reports.tips.payee_manage_gone")
	case errors.Is(err, data.ErrPayeeRetired):
		common.LocalizedError(w, r, http.StatusConflict, "reports.tips.payee_manage_retired")
	case errors.Is(err, data.ErrPayeeNameTaken):
		common.LocalizedError(w, r, http.StatusConflict, "reports.tips.payee_name_taken")
	case errors.Is(err, data.ErrPayeeNameHeldByUser):
		common.LocalizedError(w, r, http.StatusConflict, "reports.tips.payee_name_held")
	case errors.Is(err, data.ErrPayeeNameInvalid):
		common.LocalizedError(w, r, http.StatusBadRequest, "reports.tips.payee_name_invalid")
	default:
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.tips.payee_manage_failed", op, err)
	}
}

func registerTipsPayeeManageAPI(mux *http.ServeMux, d *common.Deps) {
	authRepo := data.NewAuthRepo(d.Db)
	mux.HandleFunc("POST /api/reports/tips-payees/{id}/name", func(w http.ResponseWriter, r *http.Request) {
		if !payeeManageGuard(d, w, r) || payeeManageFollowerRefusal(d, authRepo, w, r, r.PathValue("id"), false) {
			return
		}
		name, err := authRepo.CorrectPayeeName(r.Context(), r.PathValue("id"), r.FormValue("name"),
			getSessionUserID(r), time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			payeeManageError(w, r, err, "tips_payee_correct")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": r.PathValue("id"), "name": name}, "error": nil})
	})
	mux.HandleFunc("POST /api/reports/tips-payees/{id}/remove", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !payeeManageGuard(d, w, r) || payeeManageFollowerRefusal(d, authRepo, w, r, id, true) {
			return
		}
		short := id
		if len(short) > 6 {
			short = short[:6]
		}
		former := fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "reports.tips.payee_former_name"), short)
		deleted, err := authRepo.RemovePayee(r.Context(), id, former, getSessionUserID(r), time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			payeeManageError(w, r, err, "tips_payee_remove")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": id, "deleted": deleted}, "error": nil})
	})
}
