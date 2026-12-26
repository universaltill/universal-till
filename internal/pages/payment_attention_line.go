package pages

import (
	"net/http"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// paymentAttentionEvent asks for the line again at once (HX-Trigger), after a
// manager settled a payment.
const paymentAttentionEvent = "ut:payment-attention"

// registerPaymentAttentionLine: GET /ui/payment-attention-line (ut-docs#8841),
// loaded by base.html on every page and polled. It counts the rows of the
// Payments needing attention card, so it shows exactly while that card has
// something to settle. Empty 200 for anyone who may not open the card: it needs
// the refund permission and stands on the Settings page.
func registerPaymentAttentionLine(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /ui/payment-attention-line", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !canPerform(d, r, legAttentionAction) || !canPerform(d, r, "settings") {
			return
		}
		rows, err := attentionLegs(r.Context(), d)
		if err != nil {
			logging.L().Errorf("payment attention line: %v", err)
			w.WriteHeader(http.StatusNoContent) // htmx swaps nothing: the line that is shown stays
			return
		}
		if len(rows) == 0 {
			return
		}
		httpx.RenderPartial("ui/partials/payment_attention_line.html", map[string]any{"Count": len(rows)})(w, r)
	})
}
