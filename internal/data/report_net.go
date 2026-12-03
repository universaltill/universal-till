package data

import "github.com/universaltill/universal-till/internal/money"

// DisplayNet is the one definition of the "Net" figure shown on Reports
// (KPI tile, day-end rows, done message), the printed Z / day-so-far X and the
// shift X report (ut-docs#7774): sales after refunds, EXCLUDING tax — the same
// meaning as the article-group/operator/tax-band "Net" columns
// (sale_lines.total_before_tax).
//
// netAfterRefunds is gross − refunds (tax-inclusive: sales.total is the
// customer-paid gross in both pricing modes, internal/pos/sales.go);
// taxNet is tax on sales − tax on refunds. Discounts are already out of
// sales.total; tips never in it.
//
// The STORED EODReport.Net / XReport.Net (archive JSON, exports, audit
// payloads, X JSON net_minor) keep meaning gross − refunds — never
// change them; derive the displayed figure here.
func DisplayNet(netAfterRefunds, taxNet money.Money) money.Money {
	return netAfterRefunds.Sub(taxNet)
}

// DisplayNet: archived reports carry net and tax_net, so this works for every
// report archived before #7774 too (archive is write-once).
func (r EODReport) DisplayNet() money.Money {
	return DisplayNet(money.FromMinor(r.Net), money.FromMinor(r.TaxNet))
}

// DisplayNet is the tax-exclusive Net of a shift X report (see DisplayNet).
func (r XReport) DisplayNet() money.Money { return DisplayNet(r.Net, r.Tax) }
