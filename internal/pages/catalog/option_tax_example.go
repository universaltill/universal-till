package catalog

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// optionTaxExample answers the line under an option form: the rate a drink
// gets with this option, before anything is saved, with one item of the group
// as the example (ADR-0294 section 8). It says what the till charges, never
// which rate is right.
func optionTaxExample(w http.ResponseWriter, r *http.Request, d *common.Deps) {
	ctx, locale := r.Context(), httpx.ResolveLocale(w, r)
	view := map[string]any{}
	render := func() { httpx.RenderPartial("ui/partials/option_tax_example.html", view)(w, r) }
	items, err := data.NewModifierRepo(d.Db).OptionTaxExampleItems(ctx)
	if err != nil {
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "modifiers.error.server", "catalog", err)
		return
	}
	item, ok := items[strings.TrimSpace(r.FormValue("groupId"))]
	if !ok {
		view["NoItem"] = true
		render()
		return
	}
	st := d.CurrentState()
	delta := int64(0)
	if major := strings.TrimSpace(r.FormValue("priceDeltaMajor")); major != "" {
		if delta, err = httpx.ParseMoneyMajorIn(major, httpx.CurrencyByCode(st.Currency).Decimals, locale); err != nil {
			render() // still being typed: nothing to show
			return
		}
	}
	option := pos.TaxChoice{Code: strings.TrimSpace(r.FormValue("taxCodeId"))}
	if option.Code != "" {
		codes, err := data.NewCatalogRepo(d.Db).ListAllTaxCodes(ctx)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "modifiers.error.server", "catalog", err)
			return
		}
		found := false
		for _, c := range codes {
			if c.ID == option.Code {
				option.RateBP, found = int(c.RateBP), true
			}
		}
		if !found {
			render()
			return
		}
	}
	with, without := d.Engine.OptionTaxExample(item, option), d.Engine.OptionTaxExample(item, pos.TaxChoice{})
	if with.Blocked || without.Blocked {
		view["Blocked"] = true
		render()
		return
	}
	price := money.FromMinor(item.PriceMinor + delta)
	view["Head"] = fmt.Sprintf(httpx.T(locale, "catalog.modifiers.tax_example"), item.Name, httpx.FormatMoneyDisplay(price.Minor(), locale))
	row := func(labelKey string, withBP, withoutBP int) string {
		tax, _ := pos.ComputeTaxBasisPoints(price, withBP, st.TaxInclusive)
		return fmt.Sprintf(httpx.T(locale, "catalog.modifiers.tax_example_row"), httpx.T(locale, labelKey),
			httpx.FormatPercentBP(int64(withBP), locale), httpx.FormatMoneyDisplay(tax.Minor(), locale), httpx.FormatPercentBP(int64(withoutBP), locale))
	}
	if httpx.OrderTypeOff() {
		view["Rows"] = []string{row("catalog.modifiers.tax_example_always", with.DineInBP, without.DineInBP)}
	} else {
		view["Rows"] = []string{row("basket.order_type.dine_in", with.DineInBP, without.DineInBP), row("basket.order_type.takeaway", with.TakeawayBP, without.TakeawayBP)}
	}
	render()
}
