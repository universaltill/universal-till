package pages

import (
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// storeAllCountriesParam is the Plugin Store's "Show plugins for all
// countries" toggle (query string, so it works with no script and keeps the
// filter and the category counts in one place, the server).
const storeAllCountriesParam = "all_countries"

// storeMarketMatches reports whether a listing's declared markets cover the
// shop's country. An empty list means every market (ADR-0129 §3) and an
// unknown shop country means nothing can be told apart: both show the
// listing. This is a browsing aid only, never a safeguard: the listing's own
// page, Download and Install do not read it, and the legal gates stay in
// internal/fiscal (ADR-0129 §1, ADR-0048).
func storeMarketMatches(markets []string, country string) bool {
	country = strings.ToUpper(strings.TrimSpace(country))
	if len(markets) == 0 || country == "" {
		return true
	}
	for _, m := range markets {
		if strings.EqualFold(strings.TrimSpace(m), country) {
			return true
		}
	}
	return false
}

// storeShopCountry is the shop's country as the till knows it ("" when unset).
func storeShopCountry(r *http.Request, d *common.Deps) string {
	if d == nil || d.Settings == nil {
		return ""
	}
	v, _, _ := d.Settings.Get(r.Context(), common.KeyCountry)
	return strings.ToUpper(strings.TrimSpace(v))
}

// storeMarketsLabel is the codes shown on a country-specific listing
// ("DE, TR"); "" for a listing that is for every market.
func storeMarketsLabel(markets []string) string {
	out := make([]string, 0, len(markets))
	for _, m := range markets {
		if m = strings.ToUpper(strings.TrimSpace(m)); m != "" {
			out = append(out, m)
		}
	}
	return strings.Join(out, ", ")
}

// storeFilterByCountry drops the listings that are for other countries unless
// showAll. A listing the shop already acted on (installed, downloaded, or with
// an install state such as downloading or failed) always stays: hiding it would
// hide its progress or failure (review 1220 S7), and it is not counted as
// hidden. It returns the kept list and how many listings the filter hides
// (so the page knows whether to offer the toggle).
func storeFilterByCountry(items []storeItem, country string, showAll bool) (kept []storeItem, offMarket int) {
	kept = make([]storeItem, 0, len(items))
	for _, it := range items {
		if storeMarketMatches(it.Markets, country) || it.Installed || it.Downloaded || it.StatusState != "" {
			kept = append(kept, it)
			continue
		}
		offMarket++
		if showAll {
			kept = append(kept, it)
		}
	}
	return kept, offMarket
}

// storeWithAllCountries adds the toggle to a store URL, so a listing's page
// and its back link keep "all countries" on (review 1220 S7).
func storeWithAllCountries(href string, showAll bool) string {
	if !showAll {
		return href
	}
	sep := "?"
	if strings.Contains(href, "?") {
		sep = "&"
	}
	return href + sep + storeAllCountriesParam + "=1"
}
