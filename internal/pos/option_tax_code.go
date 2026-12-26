package pos

import "github.com/universaltill/universal-till/internal/data"

// The tax code of a chosen modifier option. A chosen option that carries a
// code replaces the item's own; an option without one has no say. When the
// chosen options name different codes the line is charged the highest of
// their rates, worked out anew for every order type: the till cannot know
// which option decides, and must never pick the lower tax by itself.

type optionTaxChoice struct {
	code   string
	rateBP int
}

// optionTaxChoices lists the different tax codes the chosen options name, in
// the order chosen. nil (the usual case) allocates nothing.
func optionTaxChoices(mods []data.SelectedModifier) []optionTaxChoice {
	var out []optionTaxChoice
next:
	for _, m := range mods {
		if m.TaxCodeID == "" {
			continue
		}
		for _, c := range out {
			if c.code == m.TaxCodeID {
				continue next
			}
		}
		out = append(out, optionTaxChoice{m.TaxCodeID, m.TaxRateBP})
	}
	return out
}

// withOptionTaxCode returns base with the tax code its chosen options ask for.
//
// The line's own code matters even when the options disagree (the rate is then
// worked out from all of them, effectiveTaxRateBPFor): an older till that
// re-parks the sale keeps only the line's code. So it is the code that is
// dearest now, then dearest under the other order type, then by its own rate.
//
// Never called with s.mu held: it may ask the tax plugin (ut-docs#1317).
func (s *Service) withOptionTaxCode(base BasketLine, mods []data.SelectedModifier) BasketLine {
	choices := optionTaxChoices(mods)
	if len(choices) == 0 {
		return base
	}
	best := choices[0]
	if len(choices) > 1 {
		s.mu.Lock()
		asker, now, defaultRateBP := s.taxAsker, NormalizeLineOrderType(s.orderType), s.cfg.TaxRateBasisPoints
		s.mu.Unlock()
		other := OrderTypeTakeaway
		if now == OrderTypeTakeaway {
			other = ""
		}
		var bestRank [3]int
		for i, c := range choices {
			nowBP, _ := codeTaxRateBP(base, c, asker, now, defaultRateBP)
			otherBP, _ := codeTaxRateBP(base, c, asker, other, defaultRateBP)
			if rank := [3]int{nowBP, otherBP, c.rateBP}; i == 0 || higherRank(rank, bestRank) {
				best, bestRank = c, rank
			}
		}
	}
	base.TaxCodeID, base.TaxRateBP = best.code, best.rateBP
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

// codeTaxRateBP is the rate line would be charged under one tax code.
func codeTaxRateBP(l BasketLine, c optionTaxChoice, asker TaxRateAsker, orderType string, defaultRateBP int) (int, bool) {
	l.TaxCodeID, l.TaxRateBP = c.code, c.rateBP
	return singleCodeTaxRateBP(l, asker, orderType, defaultRateBP)
}
