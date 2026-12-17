package pos

import (
	"errors"
	"strings"

	"github.com/universaltill/universal-till/internal/money"
)

// ErrNonCashOvertender is returned by CheckNonCashOvertender (ut-docs#7590).
var ErrNonCashOvertender = errors.New("non-cash payment exceeds the amount still due")

// CheckNonCashOvertender refuses a non-cash leg that would be charged more than
// the sale still needs after the legs before it (ut-docs#7590): a card can't
// be charged more than is due. What a leg is charged is what its authorize
// asks for: Amount less the tip, and less ChangeGiven only for a method in
// changeNetted (the fiscal device nets change out of its authorize; a card
// reader is asked for the gross Amount, so "change" on a card leg never
// shrinks the charge). Cash (cashIDs: payment_methods.type = 'cash') may
// overtender because it gives change, and a tracked voucher leg has its own
// cap (ErrVoucherOvertender). The legs before count at their net (Amount -
// ChangeGiven - TipAmount). Not applied by CompleteSale/netPayments, so a
// journal replay never refuses.
func CheckNonCashOvertender(in SaleInput, cashIDs, changeNetted map[string]bool) error {
	total, err := coverageTotal(in)
	if err != nil {
		return err
	}
	var before money.Money
	for _, p := range in.Payments {
		if !cashIDs[p.MethodID] && strings.TrimSpace(p.VoucherID) == "" {
			charged := p.Amount - p.TipAmount
			if changeNetted[p.MethodID] {
				charged -= p.ChangeGiven
			}
			if charged > total-before {
				return ErrNonCashOvertender
			}
		}
		before += p.Amount - p.ChangeGiven - p.TipAmount
	}
	return nil
}

// AssignCashChange gives change for cash handed over above what is due
// (ut-docs#8465, owner 2026-12-16: we are live). Whatever the legs pay above
// the sale total (each at Amount - ChangeGiven - TipAmount) becomes
// ChangeGiven on the cash legs, last leg first, so takings equal the sale
// total, the drawer expects the right cash and the receipt prints Cash and
// Change. Amount stays what was handed over. A cash leg never gives back its
// own tip. An excess no cash leg can give back (a card or other non-cash
// over-tender) is ErrNonCashOvertender: a card is never charged more than the
// sale. A short tender is returned unchanged for CheckPaymentCoverage.
// cashIDs is payment_methods.type = 'cash' (POSRepo.CashMethodIDs); a tracked
// voucher leg never gives change. The input slice is not written.
func AssignCashChange(in SaleInput, cashIDs map[string]bool) ([]PaymentInput, error) {
	total, err := coverageTotal(in)
	if err != nil {
		return nil, err
	}
	out := make([]PaymentInput, len(in.Payments))
	copy(out, in.Payments)
	var net money.Money
	for _, p := range out {
		applied := p.Amount.Sub(p.ChangeGiven)
		if !in.LegacyTipCoverage {
			applied = applied.Sub(p.TipAmount)
		}
		net = net.Add(applied)
	}
	excess := net.Sub(total)
	for i := len(out) - 1; i >= 0 && excess.IsPositive(); i-- {
		p := &out[i]
		if !cashIDs[p.MethodID] || strings.TrimSpace(p.VoucherID) != "" {
			continue
		}
		room := p.Amount.Sub(p.ChangeGiven).Sub(p.TipAmount)
		if !room.IsPositive() {
			continue
		}
		take := excess
		if room < take {
			take = room
		}
		p.ChangeGiven = p.ChangeGiven.Add(take)
		excess = excess.Sub(take)
	}
	if excess.IsPositive() {
		return nil, ErrNonCashOvertender
	}
	return out, nil
}
