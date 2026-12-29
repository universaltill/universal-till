package pages

import (
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// currencyOwnSymbolForm is the settings card's view of the shop's own
// currency symbol: the text and position in force for the CURRENT currency
// (a record of another currency shows as none).
type currencyOwnSymbolForm struct {
	Text  string
	After bool
}

func currencyOwnSymbolView(st common.RuntimeState) currencyOwnSymbolForm {
	code, text, after, ok := httpx.ParseCurrencyOwnSymbol(st.CurrencyOwnSymbol)
	if !ok || code != st.Currency {
		// Nothing chosen yet: offer the place the shop's language uses.
		return currencyOwnSymbolForm{After: httpx.MoneySignFollows(httpx.DefaultLocale())}
	}
	return currencyOwnSymbolForm{Text: text, After: after}
}
