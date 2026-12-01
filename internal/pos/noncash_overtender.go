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
