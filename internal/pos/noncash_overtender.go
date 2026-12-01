package pos

import (
	"errors"
	"strings"

	"github.com/universaltill/universal-till/internal/money"
)

// ErrNonCashOvertender is returned by CheckNonCashOvertender (ut-docs#7590).
var ErrNonCashOvertender = errors.New("non-cash payment exceeds the amount still due")

// CheckNonCashOvertender refuses a non-cash leg whose net (Amount - ChangeGiven
// - TipAmount) is more than the sale still needs after the legs before it
// (ut-docs#7590): a card can't be charged more than is due. Cash (cashIDs:
// payment_methods.type = 'cash') may overtender because it gives change, and a
// tracked voucher leg has its own cap (ErrVoucherOvertender). Not applied by
// CompleteSale/netPayments, so a journal replay never refuses.
func CheckNonCashOvertender(in SaleInput, cashIDs map[string]bool) error {
	total, err := coverageTotal(in)
	if err != nil {
		return err
	}
	var before money.Money
	for _, p := range in.Payments {
		net := p.Amount - p.ChangeGiven - p.TipAmount
		if !cashIDs[p.MethodID] && strings.TrimSpace(p.VoucherID) == "" && net > total-before {
			return ErrNonCashOvertender
		}
		before += net
	}
	return nil
}
