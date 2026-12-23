package pages

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"net/http"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/ui"
)

func registerBasket(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("/ui/basket", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#6925: a client that lost a tender's response asks for the
		// sale's receipt. A plain read (New customer, auto-reset, first
		// paint) never carries the header and keeps the live basket.
		// ut-docs#8076 (ADR-0277): the till decides once, under one lock, and
		// says so in X-UT-Tender-Outcome; with no valid request id (a stale
		// client) it never says "none".
		if r.Header.Get("X-UT-Tender-Lost") == "1" {
			actor := getSessionUserID(r)
			var outcome pos.TenderOutcome
			var sale pos.CompletedSale
			if id := validReqID(r.Header.Get("X-UT-Tender-Request")); id != "" {
				outcome, sale = d.Engine.TenderOutcomeFor(id, actor)
			} else {
				outcome, sale = d.Engine.LegacyTenderOutcome(actor)
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-UT-Tender-Outcome", string(outcome))
			switch outcome {
			case pos.OutcomeRecovered:
				writeRecoveredSale(w, r, sale)
				return
			case pos.OutcomePending:
				w.Header().Set("X-UT-Tender-In-Flight", "1")
			}
		}
		view, err := basketViewFor(w, r)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "basket.error.server", "basket", err)
			return
		}
		// ut-docs#6909: a client that lost a tender's response re-reads the
		// basket; this header tells it the tender is still running here, so it
		// keeps its gate and asks again instead of showing a stale basket.
		if r.Header.Get("X-UT-Tender-Lost") != "1" && d.Engine.TenderInFlight() {
			w.Header().Set("X-UT-Tender-In-Flight", "1")
		}
		_ = renderCurrentBasket(d, view, w)
	})
}

// basketViewFor and renderCurrentBasket are the one render path for the
// cashier's #basket fragment, shared by GET /ui/basket and GET /'s first
// paint (basketFirstPaint, ut-docs#3000) so both emit byte-identical markup.
func basketViewFor(w http.ResponseWriter, r *http.Request) (*ui.BasketView, error) {
	return ui.NewBasketView(httpx.FuncsFor(httpx.ResolveLocale(w, r)))
}

func renderCurrentBasket(d *common.Deps, view *ui.BasketView, out io.Writer) error {
	b, _ := d.Engine.Scan("")
	return view.Render(out, b)
}

// basketFirstPaint renders the sale screen's basket for GET /'s first paint
// (ut-docs#3000): measured on a real Android tablet, the basket arrived only
// after the page had painted, in a second /ui/basket request. Same render
// path as that route, trusted as template.HTML because it IS our own
// template's output. "" when there is no Engine (bare test Deps) or the
// render failed: index.html then keeps the lazy hx-trigger="load"
// placeholder, never a blank or half-rendered basket. A var so a test can
// force the failure path.
var basketFirstPaint = func(d *common.Deps, w http.ResponseWriter, r *http.Request) template.HTML {
	if d.Engine == nil {
		return ""
	}
	view, err := basketViewFor(w, r)
	if err != nil {
		logging.L().Warnf("index: inline basket: %v", err)
		return ""
	}
	var buf bytes.Buffer
	if err := renderCurrentBasket(d, view, &buf); err != nil {
		logging.L().Warnf("index: inline basket: %v", err)
		return ""
	}
	return template.HTML(buf.String()) //nolint:gosec // our own html/template output (basket.html), already escaped
}

// writeRecoveredSale re-shows a completed sale's receipt to a client that lost
// the tender response (ut-docs#6925): the exact view the tender carried, under
// one non-modal notice. Never printed again; Print is the receipt's button.
func writeRecoveredSale(w http.ResponseWriter, r *http.Request, sale pos.CompletedSale) {
	locale := httpx.ResolveLocale(w, r)
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<div class="basket receipt-view" id="basket"><p class="receipt-recovered-notice" role="status" data-testid="receipt-recovered-notice">%s</p>%s</div>`,
		template.HTMLEscapeString(httpx.T(locale, "pos.tender.recovered_receipt")), sale.ViewHTML)
}
