package pages

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The gift voucher overview in my. (ut-docs#8963, #3384): view only.

// maxReportedVouchers bounds the list; the totals count every voucher.
const maxReportedVouchers = 200

type voucherReportRow struct {
	Last4         string `json:"last4"`
	OriginalMinor int64  `json:"original_minor"`
	BalanceMinor  int64  `json:"balance_minor"`
	Currency      string `json:"currency"`
	Status        string `json:"status"`
	CreatedAt     string `json:"created_at"`
}

type vouchersReport struct {
	Total int `json:"total"`
	// Active and OpenMinor: vouchers with money on them, in the shop's currency.
	Active    int                `json:"active"`
	OpenMinor int64              `json:"open_minor"`
	Items     []voucherReportRow `json:"items"`
}

// remoteVouchersReport is the check-in report of `vouchers`. A voucher's
// number is money to whoever knows it, so only its last four characters leave
// the till, and never the holder.
func remoteVouchersReport(ctx context.Context, d *common.Deps) any {
	rows, err := data.NewPOSRepo(d.Db).ListVouchers(ctx, data.VoucherFilter{})
	if err != nil {
		logging.L().Warnf("cloudsync: vouchers report: %v", err)
		return nil
	}
	out := vouchersReport{Total: len(rows), Items: []voucherReportRow{}}
	for _, v := range rows {
		if v.Status == "active" && v.BalanceMinor > 0 {
			out.Active++
			out.OpenMinor += v.BalanceMinor
		}
		if len(out.Items) < maxReportedVouchers {
			out.Items = append(out.Items, voucherReportRow{
				Last4: voucherTail(v.ID), OriginalMinor: v.OriginalAmountMinor, BalanceMinor: v.BalanceMinor,
				Currency: v.Currency, Status: v.Status, CreatedAt: v.CreatedAt,
			})
		}
	}
	return out
}

// voucherTail is the last four characters of a number of eight or more; a
// shorter one shows nothing, since four would give most of it away.
func voucherTail(id string) string {
	r := []rune(strings.TrimSpace(id))
	if len(r) < 8 {
		return ""
	}
	return string(r[len(r)-4:])
}
