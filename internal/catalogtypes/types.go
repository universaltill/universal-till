package catalogtypes

import "github.com/universaltill/universal-till/catimport/catalogrules"

type ItemInput struct {
	ID          string
	SKU         string
	Name        string
	BasePrice   int64
	Unit        string
	CategoryID  *string
	BrandID     *string
	TaxCodeID   *string
	IsWeighed   bool
	Description string
	IsActive    bool
	// IsSampleData marks rows inserted by the opt-in demo catalogue seed
	// (ut-docs#539) so the UI can badge them.
	IsSampleData bool
	// StockUntracked marks an item that carries no stock movements or
	// inventory row at all (ut-docs#1850), independent of the shop-wide
	// AllowNegativeInventory switch. Named in the inverted sense so its
	// Go zero value (false) means "tracked" — see
	// 013_items_stock_untracked.sql for why that direction matters.
	StockUntracked bool
	// AgeRestricted marks an item the merchant only sells after a staff ID
	// check (ut-docs#3340, 055_items_age_restricted.sql): the till asks the
	// cashier to record an ID-check outcome before tender, and the
	// self-order kiosk refuses to take payment for it. Named so its Go zero
	// value (false) means "unrestricted" — the same safe default the
	// column's DEFAULT 0 gives every existing item on upgrade.
	AgeRestricted bool
	// ItemType is the item's type (ut-docs#4214, 071_items_item_type.sql):
	// ItemTypeStandard (an ordinary product) or ItemTypeGiftVoucher (selling
	// it issues a voucher — the till asks for its value and card number,
	// and the sale books the voucher, never product revenue, stock or
	// discounts). "" is read as standard on every write path
	// (NormalizeItemType), so the Go zero value keeps today's behaviour.
	ItemType string
	// Color is this item's tile swatch (ut-docs#1901) — one of
	// ItemColors()' fixed hex values, e.g. "#0f172a", or "" for none.
	// Renders as the sale-screen tile's solid background for a photo-less
	// item (ButtonVM.Color/--tile-color, buttons.html's product-tile) and
	// as a small dot in the catalog list. Always validated against
	// ItemColors() before it reaches this field on the write path — see
	// ValidItemColor and internal/pages/catalog's validateLookups — since
	// it flows into a CSS custom property downstream and an arbitrary
	// string is not safe to trust there.
	Color string
	// NetQuantityValue/NetQuantityUnit are a pre-packed item's net content
	// (ut-docs#3391, Price Marking Order 2004): grams ("g"), millilitres
	// ("ml") or a plain count ("ea"). Both nil = none configured; both are
	// set or neither — ValidNetQuantity is the rule every write path checks.
	// The shelf label turns them into a unit price (per kg / per litre /
	// per item) when the shop opts in.
	NetQuantityValue *int64
	NetQuantityUnit  *string
	// Tags are the item's tags as display labels in attach order
	// (ut-docs#7870, ADR-0246, migration 143). Read-only here: no insert or
	// update path reads this field (tags are written through
	// data.ItemPatch.Tags / CatalogRepo.SetItemTags), and only the readers
	// that say so fill it — the catalog list's rows do, ListItems does not.
	Tags []string
}

// Item types (items.item_type, migration 071's CHECK — ut-docs#4214).
// Defined once in the shared catimport module's catalogrules (ADR-0164 §1,
// ut-docs#4525), which the parser checks against too.
const (
	ItemTypeStandard    = catalogrules.ItemTypeStandard
	ItemTypeGiftVoucher = catalogrules.ItemTypeGiftVoucher
)

// NormalizeItemType maps "" to ItemTypeStandard and reports whether the
// result is one of the known types. Every write path calls it, so an
// unknown value is refused with a clear error before it reaches the CHECK.
func NormalizeItemType(t string) (string, bool) {
	switch t {
	case "", ItemTypeStandard:
		return ItemTypeStandard, true
	case ItemTypeGiftVoucher:
		return ItemTypeGiftVoucher, true
	}
	return t, false
}

// ApplyItemTypeRules makes in consistent with its type: a gift voucher item
// is never goods — no stock, no weight, no ID check, no net quantity
// (ut-docs#4214). Every write path that sets ItemType calls it (the item
// editor, the catalogue sync of import rows, ut-docs#7472).
func ApplyItemTypeRules(in *ItemInput) {
	if in.ItemType != ItemTypeGiftVoucher {
		return
	}
	in.StockUntracked = true
	in.IsWeighed = false
	in.AgeRestricted = false
	in.NetQuantityValue, in.NetQuantityUnit = nil, nil
}

// Net-quantity units (items.net_quantity_unit, migration 060's CHECK),
// defined once in catalogrules (ADR-0164 §1, ut-docs#4525).
const (
	NetQuantityGrams       = catalogrules.NetQuantityGrams
	NetQuantityMillilitres = catalogrules.NetQuantityMillilitres
	NetQuantityEach        = catalogrules.NetQuantityEach
)

// ValidNetQuantity reports whether a value/unit pair may be stored: both
// nil (none), or a positive value with one of the three units. It is the
// shared module's rule, so an imported pair and a saved pair can never be
// judged differently.
func ValidNetQuantity(value *int64, unit *string) bool {
	return catalogrules.ValidNetQuantity(value, unit)
}

// ItemColor is one swatch in the fixed item-color palette (ut-docs#1901).
// Key is a short, stable identifier used only for its i18n name lookup
// (I18nKey) — the value actually stored on an item and rendered into CSS
// is Hex, same shape as catimport.BuiltinIcon (Key/Path/I18nKey) that the
// built-in image picker already uses.
type ItemColor struct {
	Key     string
	Hex     string
	I18nKey string
}

// ItemColors returns the fixed, curated tile-color palette in display
// order — the SAME literal list a template ranges over to render the
// swatch picker (catalog.html's #item-color-grid, mirroring how
// .BuiltinIcons/catimport.BuiltinIcons already does for the built-in icon
// grid) and ValidItemColor checks a submitted value against. Defined once,
// here, so the picker UI and the server-side allowlist can never drift
// apart WITHIN this repo.
//
// CROSS-REPO MIRROR (ut-docs#2323): ut-cloud's
// internal/claims.CategoryColors is a hand-kept copy of this exact list
// (same eight hex values, same order) — the merchant portal's
// upsert_category form offers those swatches and refuses anything else
// before queueing, so a palette change HERE that isn't mirrored THERE
// makes the portal offer a colour this till will reject (or withhold one
// it would accept). Change both together — ut-cloud's
// internal/palettecontract.TestCategoryColorsMirrorsPOSItemColors, run by
// its manifest-contract-guard CI job against this repo's main, fails if
// the two ever diverge (ut-docs#2352); see that variable's own doc
// comment.
//
// Deliberately NOT a free color picker: a raw, unvalidated value
// would flow straight into a CSS custom property downstream
// (product-tile's --tile-color, catalog_row.html's data-color) — this
// fixed set is a real security control (no delimiter/parenthesis/
// semicolon a value could use to break out of that context can ever reach
// storage), not just a design choice. Eight curated, muted/dark tones
// consistent with the "Slate" navy/muted-accent design direction (#146) —
// deliberately avoiding a saturated primary red/green swatch.
func ItemColors() []ItemColor {
	return []ItemColor{
		{Key: "slate", Hex: "#0f172a", I18nKey: "catalog.color.slate"},
		{Key: "indigo", Hex: "#4338ca", I18nKey: "catalog.color.indigo"},
		{Key: "teal", Hex: "#0f766e", I18nKey: "catalog.color.teal"},
		{Key: "amber", Hex: "#b45309", I18nKey: "catalog.color.amber"},
		{Key: "rose", Hex: "#be185d", I18nKey: "catalog.color.rose"},
		{Key: "violet", Hex: "#7c3aed", I18nKey: "catalog.color.violet"},
		{Key: "sky", Hex: "#0369a1", I18nKey: "catalog.color.sky"},
		{Key: "stone", Hex: "#57534e", I18nKey: "catalog.color.stone"},
	}
}

// ValidItemColor reports whether hex is one of ItemColors()' fixed swatch
// values, or "" (meaning "no color set" — always allowed, it's how a
// color is cleared). Any other value — including a syntactically-valid
// hex color that just isn't in the palette — is rejected: see ItemColors'
// own doc comment for why this is a real allowlist, not merely a UX
// nicety.
func ValidItemColor(hex string) bool {
	if hex == "" {
		return true
	}
	for _, c := range ItemColors() {
		if c.Hex == hex {
			return true
		}
	}
	return false
}

type VariantInput struct {
	ID        string
	ItemID    string
	SKU       string
	Name      string
	Price     int64
	CostPrice *int64
	IsActive  bool
}

type BarcodeInput struct {
	Barcode     string
	ItemID      string
	VariantID   string
	BarcodeType string
	IsPrimary   bool
	ForVariant  bool
}
