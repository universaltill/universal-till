package pos

import "github.com/universaltill/universal-till/internal/data"

// OptionTaxRates is what one item would be charged: the rate for each order
// type. Blocked: the tax plugin gives no answer, so there is no rate to show.
type OptionTaxRates struct {
	DineInBP, TakeawayBP int
	Blocked              bool
}

// OptionTaxExample works out the rates of item, with an option that carries
// tax code option (empty Code: the item alone). It is the function that charges
// a sale, so the example can't differ from the receipt.
func (s *Service) OptionTaxExample(item data.OptionTaxExampleItem, option TaxChoice) OptionTaxRates {
	l := BasketLine{ItemID: item.ItemID, Name: item.Name, TaxCodeID: item.TaxCodeID, TaxRateBP: item.TaxRateBP}
	if option.Code != "" {
		l.Modifiers = []data.SelectedModifier{{TaxCodeID: option.Code, TaxRateBP: option.RateBP}}
	}
	s.mu.Lock()
	asker, defaultRateBP := s.taxAsker, s.cfg.TaxRateBasisPoints
	s.mu.Unlock()
	dineIn, b1 := effectiveTaxRateBPFor(l, asker, "", defaultRateBP)
	takeaway, b2 := effectiveTaxRateBPFor(l, asker, OrderTypeTakeaway, defaultRateBP)
	return OptionTaxRates{DineInBP: dineIn, TakeawayBP: takeaway, Blocked: b1 || b2}
}
