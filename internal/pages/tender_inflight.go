package pages

import (
	"encoding/json"
	"net/http"
	"regexp"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// writeTenderInFlight refuses a second cashier tender while one still runs on
// the engine (ut-docs#6909). Nothing was authorised, reversed or recorded.
// HX-Reswap none keeps the basket (and the first tender's pending swap) intact;
// HX-Trigger lets the sale screen show its non-modal notice. The split modal's
// fetch shows error.message as-is.
func writeTenderInFlight(w http.ResponseWriter, r *http.Request) {
	msg := httpx.T(httpx.ResolveLocale(w, r), "pos.tender.in_flight")
	trig, _ := json.Marshal(map[string]any{"tender-in-flight": map[string]any{}})
	w.Header().Set("HX-Reswap", "none")
	w.Header().Set("HX-Trigger", string(trig))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data":  nil,
		"error": map[string]string{"code": "tender_in_flight", "message": msg},
	})
}

// basketEdit runs h as one cashier basket mutation (ut-docs#6919): refused
// with writeTenderInFlight's 409 before h touches the engine or DB while a
// tender runs, and a tender that starts meanwhile waits for h to finish
// before it reads the basket. d.Engine is resolved per request (bare test
// Deps).
func basketEdit(d *common.Deps, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.Engine.BeginBasketEdit() {
			writeTenderInFlight(w, r)
			return
		}
		if tillRestartRefusesEdit(d) { // ut-docs#8118: an accepted restart is imminent
			writeTillRestarting(w, r)
			return
		}
		defer d.Engine.EndBasketEdit()
		h(w, r)
	}
}

// abandonOp runs h as one abandon operation (ut-docs#6923): clear, park or
// open another order over the basket. Allowed while a tender authorizes (the
// #6602 escape hatch), refused with writeTenderInFlight's 409 once a tender is
// committing its sale; a commit that starts meanwhile waits for h to finish,
// then sees the basket was abandoned. d.Engine is resolved per request.
func abandonOp(d *common.Deps, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.Engine.BeginAbandon() {
			writeTenderInFlight(w, r)
			return
		}
		defer d.Engine.EndAbandon()
		h(w, r)
	}
}

// resetUnlessCommitting resets eng as one abandon operation (ut-docs#6923,
// ut-docs#7022): false, and nothing reset, while a tender holds eng's commit
// point. It takes the engine, never d, so a kiosk route can use it. The
// admission covers only Reset().
func resetUnlessCommitting(eng *pos.Service) bool {
	if !eng.BeginAbandon() {
		return false
	}
	defer eng.EndAbandon()
	eng.Reset()
	return true
}

var tenderReqIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// validReqID returns the client's tender request id (X-UT-Tender-Request) if
// it is 32 lowercase hex characters, else "" (treated as absent; ADR-0277).
func validReqID(v string) string {
	if tenderReqIDRe.MatchString(v) {
		return v
	}
	return ""
}
