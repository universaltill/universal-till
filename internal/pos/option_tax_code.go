package pos

import "github.com/universaltill/universal-till/internal/data"

// The tax code of a chosen modifier option (ADR-0294). The line is charged the
// highest rate among the item's own tax code and the codes of all chosen
// options, worked out anew for every order type: an option can raise the tax of
// an item, never lower it. An option without a code has no say.

// TaxChoice is a tax code with its own rate. An empty Code is an item without
// one: Rate is then 0 and the shop's default rate applies.
type TaxChoice struct {
	Code   string `json:"tax_code_id,omitempty"`
	RateBP int    `json:"tax_rate_bp,omitempty"`
}

// taxChoices lists the different tax codes that decide line l when mods are
// chosen: the item's own, then the options' in the order chosen. nil when no
// option carries a code (the usual case, nothing allocated).
func taxChoices(l BasketLine, mods []data.SelectedModifier) []TaxChoice {
	var out []TaxChoice
next:
	for _, m := range mods {
		if m.TaxCodeID == "" {
			continue
		}
		if out == nil {
			out = append(out, itemTax(l))
		}
		for _, c := range out {
			if c.Code == m.TaxCodeID {
				continue next
			}
		}
		out = append(out, TaxChoice{m.TaxCodeID, m.TaxRateBP})
	}
	return out
}

// itemTax is the item's own tax code: apart from the line's once an option was
// dearer than it (BasketLine.ItemTax).
func itemTax(l BasketLine) TaxChoice {
	if l.ItemTax != nil {
		return *l.ItemTax
	}
	return TaxChoice{l.TaxCodeID, l.TaxRateBP}
}

// withOptionTaxCode returns base with the tax code that decides its tax, and
// keeps the item's own beside it when that is another one.
//
// The line's code matters although the rate is worked out from all of them
// (effectiveTaxRateBPFor): it is what an older till that re-parks the sale
// keeps. So it is the code that is dearest now, then dearest under the other
// order type, then by its own rate.
//
// Never called with s.mu held: it may ask the tax plugin (ut-docs#1317).
func (s *Service) withOptionTaxCode(base BasketLine, mods []data.SelectedModifier) BasketLine {
	own := itemTax(base)
	base.TaxCodeID, base.TaxRateBP, base.ItemTax = own.Code, own.RateBP, nil
	choices := taxChoices(base, mods)
	if len(choices) < 2 {
		return base
	}
	s.mu.Lock()
	asker, now, defaultRateBP := s.taxAsker, NormalizeLineOrderType(s.orderType), s.cfg.TaxRateBasisPoints
	s.mu.Unlock()
	other := OrderTypeTakeaway
	if now == OrderTypeTakeaway {
		other = ""
	}
	best, bestRank := own, [3]int{}
	for i, c := range choices {
		nowBP, _ := codeTaxRateBP(base, c, asker, now, defaultRateBP)
		otherBP, _ := codeTaxRateBP(base, c, asker, other, defaultRateBP)
		if rank := [3]int{nowBP, otherBP, c.RateBP}; i == 0 || higherRank(rank, bestRank) {
			best, bestRank = c, rank
		}
	}
	if best != own {
		base.TaxCodeID, base.TaxRateBP, base.ItemTax = best.Code, best.RateBP, &own
	}
	return base
}

func higherRank(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// codeTaxRateBP is the rate line l would be charged under one tax code.
func codeTaxRateBP(l BasketLine, c TaxChoice, asker TaxRateAsker, orderType string, defaultRateBP int) (int, bool) {
	l.TaxCodeID, l.TaxRateBP = c.Code, c.RateBP
	return singleCodeTaxRateBP(l, asker, orderType, defaultRateBP)
}
