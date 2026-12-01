package data

// ADR-0129 §5.4 (ut-docs#3180 part 6a): the legacy `provides` shim. Three
// first-party plugins were published before the manifest had a `provides`
// field. Until each one's next release declares it (ut-docs#3179), an
// INSTALLED one with no persisted plugin_provides row is read as providing
// its capability below, for the market given ("" = every market). A plugin
// with any persisted provides row is never shimmed: what it declares wins.
//
// The shim only reads plugins.id, which nothing but a verified install
// writes; it adds no write path. ut-docs#3182 (slice 8) deletes the one
// legacyProvides line and the helpers in this file.

type legacyProvide struct{ id, capability, market string }

// One source line on purpose: the core-neutral guard scopes a marker to its
// own line, and this is the only one. Do not wrap it.
var legacyProvides = []legacyProvide{{"com.universaltill.tax-de", "fiscal.register", "DE"}, {"com.universaltill.tax-tr", "fiscal.device", "TR"}, {"com.universaltill.integration-ai", "ai", ""}} // core-neutral:allow #3182 ADR-0129 §5.4 legacy provides shim; slice 8 deletes this line

// layoutShopTypePrefix is the capability family no reader answers for any
// more: ADR-0190 replaced the builtin layout plugin with shop-type
// templates, so `layout.shop_type:*` is ignored on every plugin (ADR-0129
// note of 2026-11-30). Install still validates and persists the value.
const layoutShopTypePrefix = "layout.shop_type:"

// EffectiveProvides is what pluginID provides for the exclusivity check:
// declared when the manifest (or its persisted rows) declares anything,
// otherwise the legacy capability of a pre-field first-party plugin,
// otherwise declared unchanged.
func EffectiveProvides(pluginID string, declared []string) []string {
	if len(declared) > 0 {
		return declared
	}
	for _, l := range legacyProvides {
		if l.id == pluginID {
			return []string{l.capability}
		}
	}
	return declared
}

// legacyIDs returns the pre-field plugin ids read as providing capability.
func legacyIDs(capability string) []string {
	var out []string
	for _, l := range legacyProvides {
		if l.capability == capability {
			out = append(out, l.id)
		}
	}
	return out
}

// legacyIDsForMarket is legacyIDs narrowed to market, compared exactly as
// given; an entry with no market is for every market.
func legacyIDsForMarket(capability, market string) []string {
	var out []string
	for _, l := range legacyProvides {
		if l.capability == capability && (l.market == "" || l.market == market) {
			out = append(out, l.id)
		}
	}
	return out
}
