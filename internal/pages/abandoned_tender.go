package pages

import (
	"context"
	"log"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// wireAbandonedTenderReversal registers the ut-docs#6602 handler on both
// engines and the table-session manager (ut-docs#6601). Idempotent; called
// from every register func whose routes can reset a basket.
func wireAbandonedTenderReversal(d *common.Deps) {
	if d == nil {
		return
	}
	if d.Engine != nil {
		d.Engine.SetAbandonedTenderHandler(abandonedTenderHandler(d))
	}
	if d.KioskEngine != nil {
		d.KioskEngine.SetAbandonedTenderHandler(abandonedTenderHandler(d))
	}
	// Table-QR session baskets (ut-docs#6601): pushed to live and future ones.
	if d.SelfOrderSessions != nil {
		d.SelfOrderSessions.SetAbandonedTenderHandler(abandonedTenderHandler(d))
	}
}

// abandonedTenderHandler reverses the captured legs of a dropped tender
// (cashier clear, park or open another order; kiosk reset; a table session
// that expired or ended) and warns about unknown legs.
// context.Background(): the reversal must survive the cashier navigating away.
func abandonedTenderHandler(d *common.Deps) pos.AbandonedTenderHandler {
	return func(reason pos.AbandonReason, t pos.PendingTender) pos.AbandonResult {
		ctx := context.Background()
		what := "tender abandoned (" + string(reason) + ")"
		failed, mainOnly := reversePaymentLegsDetail(ctx, d, t.Captured, what)
		warnUnknownLegs(t.Unknown, what)
		listUnknownLegs(ctx, d, t.Unknown)
		log.Printf("%s: %d captured leg(s) reversed, %d failed, %d of unknown outcome (ut-docs#6602, #6601)", what, len(t.Captured)-failed, failed, len(t.Unknown))
		return pos.AbandonResult{Reversed: len(t.Captured) - failed, Failed: failed, Unknown: len(t.Unknown), MainOnly: mainOnly}
	}
}

// warnUnknownLegs raises one Problems item per leg of unknown outcome. Never
// a refund: it could pay out money that was never taken.
func warnUnknownLegs(legs []pos.UnknownLeg, what string) {
	for _, l := range legs {
		logging.L().Warnf("%s with a payment of UNKNOWN outcome — method %q, amount %s, authorize_request_id %s: not reversed; check the payment provider and refund it there if it was charged (ut-docs#6602)", what, l.MethodID, httpx.FormatMoneyCode(l.Amount.Minor(), l.Currency), l.RequestID)
	}
}

// listUnknownLegs puts a dropped sale's legs of unknown outcome on the manager's
// "Payments needing attention" list now, not at the next start (ut-docs#6577):
// with the sale gone nothing else can settle them, whether or not their plugin
// can still answer. It also asks the plugin to cancel each one, in the background.
// Not every plugin can stop the machine then, so the customer may still pay the
// old request, and the toast tells the cashier to look at the machine. A tap leg
// has its own list. Best effort: an unknown leg that is not listed here is listed
// at the next start.
func listUnknownLegs(ctx context.Context, d *common.Deps, legs []pos.UnknownLeg) {
	repo := data.NewPaymentLegJournalRepo(d.Db)
	for _, l := range legs {
		if l.Tap {
			continue
		}
		cur, found, err := repo.Latest(ctx, l.RequestID)
		if cancelEvent(ctx, d, l.MethodID) != "" {
			go func() {
				defer logging.RecoverAndLog("pages.cancelAbandonedPayment")
				cancelPayment(context.WithoutCancel(ctx), d, l.MethodID, l.RequestID, cur.ReaderRef)
			}()
		}
		if err == nil && (!found || cur.State != data.LegUnknown) {
			continue
		}
		if err == nil {
			cur.State, cur.Reason, cur.At = data.LegWarned, data.LegReasonSaleAbandoned, time.Time{}
			err = repo.Append(ctx, cur)
		}
		if err != nil {
			logging.L().Warnf("payment legs: could not list authorize_request_id %s for a manager: %v (ut-docs#6577)", l.RequestID, err)
		}
	}
}

// unionCaptured: a, plus every leg of b whose RequestID is not in a.
func unionCaptured(a, b []pos.CapturedLeg) []pos.CapturedLeg {
	have := map[string]bool{}
	for _, l := range a {
		have[l.RequestID] = true
	}
	out := append([]pos.CapturedLeg(nil), a...)
	for _, l := range b {
		if !have[l.RequestID] {
			out = append(out, l)
		}
	}
	return out
}

// minusCaptured: legs of a whose RequestID is not in b.
func minusCaptured(a, b []pos.CapturedLeg) []pos.CapturedLeg {
	in := map[string]bool{}
	for _, l := range b {
		in[l.RequestID] = true
	}
	var out []pos.CapturedLeg
	for _, l := range a {
		if !in[l.RequestID] {
			out = append(out, l)
		}
	}
	return out
}

// unknownNotAsked: legs whose RequestID is not in asked.
func unknownNotAsked(legs []pos.UnknownLeg, asked map[string]bool) []pos.UnknownLeg {
	var out []pos.UnknownLeg
	for _, l := range legs {
		if !asked[l.RequestID] {
			out = append(out, l)
		}
	}
	return out
}

// abandonToastKey takes the engine's one-shot notice and returns the toast
// key (level is always "error"). ok=false when there was no notice.
func abandonToastKey(engine *pos.Service) (key string, ok bool) {
	if engine == nil {
		return "", false
	}
	r, ok := engine.TakeAbandonNotice()
	if !ok {
		return "", false
	}
	return abandonToastKeyFor(r), true
}

// abandonToastKeyFor is the toast key for one abandon result. A failure
// because an additional till cannot return a card tap names the main till.
func abandonToastKeyFor(r pos.AbandonResult) string {
	switch {
	case r.MainOnly > 0:
		return "tap.reverse.main_only"
	case r.Failed > 0 || r.Reversed == 0:
		return "pos.toast.tender_abandoned_check_provider"
	}
	return "pos.toast.tender_abandoned_returned_unknown"
}
