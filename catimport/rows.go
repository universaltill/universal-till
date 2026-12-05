package catimport

import (
	"strings"
	"unicode/utf8"

	"github.com/universaltill/universal-till/catimport/catalogrules"
)

// Row is one ADR-0051 interchange item row: what an import plugin submits
// through import_rows_submit (ADR-0161 §2) and what ToRows emits for a
// file this module parsed (ADR-0164 §1). The till's catsync decodes
// plugin rows straight into this type, so the vocabulary is defined once.
// There is deliberately no "source" field: the consumer stamps the source.
// Money is integer minor units; a rate is basis points.
type Row struct {
	ExternalID string `json:"external_id"`
	Name       string `json:"name"`
	SKU        string `json:"sku"`
	Barcode    string `json:"barcode"`
	// BarcodeType is the catimport/barcode registry id Barcode was decoded
	// with (ADR-0059), when the producer decoded it: Barcode is then that
	// decode's lookup key (an embedded-data label's zeroed template), and a
	// consumer stores it as typed instead of re-matching the key, which
	// would decode it twice (ut-docs#936). Empty = untyped: the consumer
	// matches Barcode against the shop's symbologies. It types Barcode
	// only, never Barcodes. Additive under ADR-0051 §3.
	BarcodeType  string   `json:"barcode_type,omitempty"`
	Barcodes     []string `json:"barcodes"`
	PriceMinor   *int64   `json:"price_minor"`
	CategoryPath []string `json:"category_path"` // nil = leave the category as it is
	VATRateBP    *int64   `json:"vat_rate_bp"`
	StockQty     *float64 `json:"stock_qty"`
	Active       *bool    `json:"active"`
	SoldByWeight bool     `json:"sold_by_weight"`
	// Description is the item's free-text description (line breaks are
	// fine). "" = leave the item's description as it is: a row can set one,
	// never clear one. Additive under ADR-0051 §3 (ut-docs#4542).
	Description string `json:"description,omitempty"`
	// AgeRestricted marks an item the till sells only after a staff ID
	// check (ut-docs#3340). nil = leave the item's flag as it is. Additive
	// under ADR-0051 §3.
	AgeRestricted *bool `json:"age_restricted,omitempty"`
	// NetQuantityValue/NetQuantityUnit are a pre-packed item's net content
	// (ut-docs#3391): a positive whole number of grams ("g"), millilitres
	// ("ml") or items ("ea"), the pair catalogrules.ValidNetQuantity
	// accepts. Both or neither; both nil = leave the item's as it is.
	// Additive under ADR-0051 §3.
	NetQuantityValue *int64  `json:"net_quantity_value,omitempty"`
	NetQuantityUnit  *string `json:"net_quantity_unit,omitempty"`
	// Tags are item tags to ADD to the item (ADR-0245, ut-docs#7870): free
	// text, at most catalogrules.MaxTagsPerItem of catalogrules.MaxTagRunes
	// runes each. A row never removes a tag: absent, null and [] all leave
	// the item's tags as they are. A tag the rules refuse is skipped and
	// reported on the row; the row still lands. Additive under ADR-0051 §3.
	Tags []string `json:"tags,omitempty"`
	// ItemType is the item's type (ut-docs#4214, ut-docs#7472):
	// catalogrules.ItemTypeStandard or catalogrules.ItemTypeGiftVoucher. "" =
	// standard on a new item and "leave the type as it is" on an existing one:
	// an import never changes an item's type (a row naming a different type
	// than the item has is a per-row issue). A gift voucher row's stock,
	// weight, ID check and net quantity are ignored. ToRows/RowFor never set
	// it (they still skip gift vouchers). Additive under ADR-0051 §3.
	ItemType string `json:"item_type,omitempty"`
}

// ExternalIDMaxRunes is ADR-0161 §3's bound on external_id; a longer
// source id would be refused by every consumer.
const ExternalIDMaxRunes = 128

// ToRows turns a parsed file into ADR-0051 rows, in file order, skipping
// every item RowFor refuses. A caller that reports per item (a preview, a
// row report) calls RowFor on res.Items itself.
func ToRows(res Result) []Row {
	out := make([]Row, 0, len(res.Items))
	for _, it := range res.Items {
		if r, ok := RowFor(it); ok {
			out = append(out, r)
		}
	}
	return out
}

// RowFor maps one item to its row. ok is false for an item that can't be a
// row:
//   - it carries a blocking Issue (missing name, bad price, ...);
//   - it isn't a standard item (a gift voucher): a file-parsed voucher is
//     never a row, because ut-cloud's catalogue import consumes these rows
//     and has no gift-voucher apply for them; a plugin may still submit
//     `item_type: gift_voucher` rows to a till (ut-docs#7472).
//
// The non-blocking issues (a dropped barcode, an unparseable tax rate, a
// de-duplicated SKU) don't stop a row — the field is simply absent, as the
// till's own importer treats them. The SKU is never invented here: a row
// without one stays without one, and the consumer generates it in the
// till's PreviewItemSKU format (#1459, ADR-0164 §3), so it can count what
// it generated.
func RowFor(it ImportItem) (Row, bool) {
	if it.Issue != "" {
		return Row{}, false
	}
	if it.ItemType != "" && it.ItemType != catalogrules.ItemTypeStandard {
		return Row{}, false
	}
	price := it.PriceMinor
	r := Row{
		Name:         it.Name,
		SKU:          it.SKU,
		Barcode:      it.Barcode,
		BarcodeType:  it.BarcodeType,
		PriceMinor:   &price,
		SoldByWeight: it.IsWeighed,
	}
	if utf8.RuneCountInString(it.ExternalID) <= ExternalIDMaxRunes {
		r.ExternalID = it.ExternalID
	}
	r.Description = strings.TrimSpace(it.Description)
	// Only true is a statement: a file without the "Age restricted" column
	// parses exactly like one that says No, so false would clear a flag
	// the merchant set at the till. An unrestricted item leaves it as is.
	if it.AgeRestricted {
		yes := true
		r.AgeRestricted = &yes
	}
	// The parser keeps the pair only once catalogrules.ValidNetQuantity
	// accepted it (a bad one is a NetQuantityIssue and left nil).
	if it.NetQuantityValue != nil && it.NetQuantityUnit != nil {
		v, u := *it.NetQuantityValue, *it.NetQuantityUnit
		r.NetQuantityValue, r.NetQuantityUnit = &v, &u
	}
	if len(it.Tags) > 0 {
		r.Tags = append([]string(nil), it.Tags...)
	}
	// Department is the axis categories nest under (an ERP master), so it
	// is the path's first level.
	for _, level := range []string{it.Department, it.Category} {
		if level = strings.TrimSpace(level); level != "" {
			r.CategoryPath = append(r.CategoryPath, level)
		}
	}
	// Only a source that said so (Epos Now SellOnTill, an export's Active
	// column) states it; every other row leaves the item's flag as it is.
	if it.HasActive {
		a := it.Active
		r.Active = &a
	}
	if it.HasTax {
		bp := int64(it.TaxRateBP)
		r.VATRateBP = &bp
	}
	// A source that says it doesn't track the item still writes a quantity
	// for it; that number is not a stock level (ut-docs#1843).
	if it.HasStock && (!it.HasTracksStock || it.TracksStock) {
		q := it.Stock
		r.StockQty = &q
	}
	return r, true
}

// sourceExternalID reads the row's stable source id for the formats that
// have one (ADR-0164 §1); get returns a field's trimmed cell value.
func sourceExternalID(format string, get func(field string) string) string {
	switch format {
	case FormatLoyverse:
		// Variants share a Handle, so the SKU qualifies it on every row
		// that has one — never only when the Handle repeats in this file,
		// or adding a variant in a later export would change the ids of
		// the items already imported (ADR-0164 re-import idempotency).
		return joinExternalID(get("handle"), get("sku"))
	case FormatSquare:
		return get("token")
	case FormatSumUp:
		return joinExternalID(get("item_id"), get("variant_id"))
	case FormatShopify:
		return joinExternalID(get("handle"), get("variant_sku"))
	}
	return ""
}

// joinExternalID qualifies base with qual ("tee/SH-TEE-S"); no base, no id;
// no qual, the bare base. The id depends on the row alone, so it is the
// same in every export. Two rows with the same base and no (or the same)
// qual get the same id: the consumer reports the repeat as a row issue
// (catsync's external_id_duplicate), never a guess.
func joinExternalID(base, qual string) string {
	switch {
	case base == "":
		return ""
	case qual == "":
		return base
	}
	return base + "/" + qual
}
