package pages

import (
	"context"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8965: a card machine can cancel a whole payment until its day end. The
// customer then sees no charge and needs no card. A plugin that can do it says so
// (plugins.SameDayVoidField); core then sends the full refund of a payment of
// today with "void": true. When the machine refuses, nothing moved, and a refund
// to the card is a new request that the cashier has to ask for (refund_way=card).

const (
	// refundWayCard is the form value of that deliberate step.
	refundWayCard = "card"
	// declineCodeVoidNotPossible: the payment was not cancelled, no money moved.
	declineCodeVoidNotPossible = "void_not_possible"
	refundVoidNotPossibleText  = "refund.error.void_not_possible"
)

// refundAsVoid decides whether this refund goes out as a cancellation. baseID is
// the request id of the plain refund. A request that was asked before and was not
// clearly refused is repeated as what it was, whatever the day or the plugin says
// now: only the same request can tell what happened to it.
func refundAsVoid(ctx context.Context, d *common.Deps, repo *data.PaymentLegJournalRepo, saleID, method, baseID string,
	legs []refundLeg, legRefunds []data.RefundLegRefund, total int64, way string) (bool, error) {
	if way == refundWayCard {
		return false, nil // an open cancellation refuses it (OpenRefundLegs)
	}
	for _, void := range []bool{true, false} {
		id := baseID
		if void {
			id += data.RefundVoidSuffix
		}
		cur, ok, err := repo.Latest(ctx, data.RefundLegKey(saleID, method, id))
		if err != nil {
			return false, err
		}
		if ok && cur.State != data.LegDeclined {
			return void, nil
		}
	}
	leg, ok := refundWholeLeg(legs, legRefunds, total)
	if !ok {
		return false, nil
	}
	start, _, err := d.Settings.Get(ctx, keyReportsBusinessDayStart)
	if err != nil {
		return false, err
	}
	if !paidThisBusinessDay(leg.PaidAt, start, time.Now()) {
		return false, nil
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.EntryKey == method && e.TriggerEvent != "" { // the one the refund is sent to
			return plugins.SameDayVoidFromConfig(e.ConfigJSON), nil
		}
	}
	return false, nil
}

// refundWholeLeg is the one payment this refund pays back in full. Not when a tip
// was paid with it (the return does not contain the tip), and not when anything
// was already paid back or that is not known.
func refundWholeLeg(legs []refundLeg, legRefunds []data.RefundLegRefund, total int64) (refundLeg, bool) {
	id := ""
	switch {
	case len(legs) == 1:
		id = legs[0].PaymentID
	case len(legRefunds) == 1:
		id = legRefunds[0].OriginalPaymentID
	}
	for _, l := range legs {
		if id != "" && l.PaymentID == id {
			return l, l.TraceID != "" && total == l.Amount && l.Remaining == l.Amount && l.TipAmount == 0 && l.Booked != nil && *l.Booked == 0
		}
	}
	return refundLeg{}, false
}

// paidThisBusinessDay: paidAt is a stored payment time, dayStart the setting
// reports.business_day_start.
func paidThisBusinessDay(paidAt, dayStart string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, paidAt)
	if err != nil {
		return false
	}
	hh, mm := parseBusinessDayStart(dayStart)
	return businessDateFor(at.In(now.Location()), hh, mm).Equal(businessDateFor(now, hh, mm))
}
