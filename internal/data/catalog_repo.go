package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/catimport/barcode"
	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/iconid"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/taxrate"
)

type CatalogRepo struct {
	db *sql.DB
	// settings reads the shop's enabled barcode symbologies (ADR-0059 §2)
	// for AddBarcode's untyped-inference path — same accessor the scan path
	// (POSRepo) and the ut-docs#935 settings checklist share.
	settings *SettingsRepo
}

var ErrInvalidEAN13 = errors.New("invalid EAN-13 barcode")

// ErrBarcodeNoSymbologyMatch reports that an untyped AddBarcode value
// matched none of the shop's enabled symbologies (ADR-0059 Decision §3's
// named rejection: no row is written, barcode_type is not set). Only
// reachable once a shop has narrowed its enabled set away from the
// CODE128/INTERNAL_PLU catch-alls — the default set accepts everything, by
// design (ADR-0059 Decision §2).
var ErrBarcodeNoSymbologyMatch = errors.New("barcode matches no enabled symbology")

// ErrVariantInactive reports that a barcode was refused because its target
// variant is switched off (is_active = 0). The scan path never resolves an
// inactive variant, so a barcode attached to one would be unreachable until
// it is reactivated. Typed so the caller can tell the operator the real
// reason instead of a generic failure (ut-docs#4343).
var ErrVariantInactive = errors.New("variant inactive")

// BarcodeConflictError reports that a barcode is already assigned to a
// different item/variant. It carries the conflicting target as structured
// data (not just prose) so a caller can resolve it to a name/SKU for the
// operator instead of exposing the raw internal ID (ut-docs#303).
type BarcodeConflictError struct {
	TargetType string // "item" or "variant"
	TargetID   string
	// Barcode is the code as submitted, when the caller set it (SaveItem
	// does, so a directive's failure text can name the code). May be "".
	Barcode string
}

func (e *BarcodeConflictError) Error() string {
	return fmt.Sprintf("barcode already assigned to %s %s", e.TargetType, e.TargetID)
}

// ErrTaxCodeNameExists reports that tax_codes.name's UNIQUE constraint
// rejected a CreateTaxCode/UpdateTaxCode call (ut-docs#259's tax-code
// management UI) -- the handler surfaces a validation message instead of a
// raw 500, same style as ErrPromotionCodeExists (pos_repo.go).
var ErrTaxCodeNameExists = errors.New("tax code name already exists")

// ErrTaxCodeNotFound reports that GetTaxCode/UpdateTaxCode's id doesn't
// match any tax_codes row.
var ErrTaxCodeNotFound = errors.New("tax code not found")

// ErrSKUExists reports that items.sku or item_variants.sku's UNIQUE
// constraint rejected a Create/UpdateItem or Create/UpdateVariant call
// (ut-docs#316's review) -- items and item_variants each carry exactly one
// UNIQUE column (sku, 001_init.sql), the same one-constraint assumption
// isUniqueViolation's ErrTaxCodeNameExists usage above already relies on,
// so the handler can surface a specific "that SKU is already in use"
// message instead of downgrading to the generic invalid-request one that
// names nothing.
var ErrSKUExists = errors.New("SKU already in use")

func NewCatalogRepo(db *sql.DB) *CatalogRepo {
	return &CatalogRepo{db: db, settings: NewSettingsRepo(db)}
}

// BarcodeExists reports whether a barcode is already attached to any item
// or variant (import dedupe).
//
// Tries the code exactly as given first, then — only on a miss — its
// canonical form (ADR-0059's zeroed embedded-data key, ut-docs#948 F6).
// Exact-first matters: a row added via AddBarcode's explicit-BarcodeType
// escape hatch (ut-docs#948 F1) is stored under the RAW code even when
// that code would otherwise infer to an embedded symbology, so
// canonicalising first would redirect the check to a key nothing was ever
// written under and miss the row that's actually there.
func (r *CatalogRepo) BarcodeExists(ctx context.Context, barcode string) (bool, error) {
	exists, err := r.barcodeExistsExact(ctx, barcode)
	if err != nil || exists {
		return exists, err
	}
	if canonical := r.canonicalBarcodeKey(ctx, barcode); canonical != barcode {
		return r.barcodeExistsExact(ctx, canonical)
	}
	return false, nil
}

func (r *CatalogRepo) barcodeExistsExact(ctx context.Context, barcode string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
SELECT (SELECT COUNT(*) FROM item_barcodes WHERE barcode = ?)
     + (SELECT COUNT(*) FROM variant_barcodes WHERE barcode = ?)`,
		barcode, barcode).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("barcode exists: %w", err)
	}
	return n > 0, nil
}

// matchBarcode resolves code against the shop's currently-enabled
// symbologies (ADR-0059 §2/§3) via the shared registry matcher — the same
// function the scan path uses, so AddBarcode and scanning can never
// disagree on what a code means. Never bricks barcode entry on a settings
// read failure: EnabledBarcodeSymbologies already returns the
// compatibility-preserving default set alongside the error, so callers
// degrade gracefully rather than erroring out.
//
// This is the single place computing a barcode match — AddBarcode's
// untyped-inference path and canonicalBarcodeKey (ut-docs#948 F6) both
// call this rather than each running their own copy of the enabledIDs
// read + Match call, per the #948 review's F-3 finding (an earlier draft
// of this method had a doc comment claiming that de-duplication while
// AddBarcode still inlined its own copy).
func (r *CatalogRepo) matchBarcode(ctx context.Context, code string) (dec barcode.Decoded, enabledIDs []string, ok bool) {
	enabledIDs, err := r.settings.EnabledBarcodeSymbologies(ctx)
	if err != nil {
		logging.L().Warnf("catalog: match barcode: enabled symbologies unavailable, using defaults: %v", err)
	}
	dec, ok = barcode.Default().Match(enabledIDs, code)
	return dec, enabledIDs, ok
}

// canonicalBarcodeKey returns the key AddBarcode's untyped-inference path
// would store for code under the shop's currently-enabled symbologies —
// the zeroed template for an embedded-data match, or code unchanged when
// nothing matches (same graceful fallback as a settings-read failure: see
// matchBarcode). Used by the BarcodeExists/DeleteBarcode pre-checks
// (ut-docs#948 F6).
func (r *CatalogRepo) canonicalBarcodeKey(ctx context.Context, code string) string {
	dec, _, ok := r.matchBarcode(ctx, code)
	if !ok {
		return code
	}
	return dec.LookupKey
}

// SKUExists reports whether an item SKU is taken (import dedupe).
func (r *CatalogRepo) SKUExists(ctx context.Context, sku string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM items WHERE sku = ?`, sku).Scan(&n); err != nil {
		return false, fmt.Errorf("sku exists: %w", err)
	}
	return n > 0, nil
}

// EnsureCategory returns the id of a category by name, creating it if
// missing (imports carry category names, not ids).
func (r *CatalogRepo) EnsureCategory(ctx context.Context, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM categories WHERE name = ? COLLATE NOCASE`, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return "", fmt.Errorf("find category: %w", err)
	}
	id = uuid.NewString()
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO categories (id, name) VALUES (?, ?)`, id, name); err != nil {
		return "", fmt.Errorf("create category: %w", err)
	}
	return id, nil
}

// ItemLabel is what a printed product label needs.
type ItemLabel struct {
	Name       string
	PriceMinor int64
	Code       string // primary barcode, else SKU
	IsWeighed  bool
	// NetQuantityValue/NetQuantityUnit are a pre-packed item's net content
	// (g / ml / ea, ut-docs#3391) — NULL when none is configured. The print
	// path turns them into a unit price when the shop opts in.
	NetQuantityValue sql.NullInt64
	NetQuantityUnit  sql.NullString
}

// GetItemLabel loads label data for one item: name, CURRENT effective price
// (an active price_history row when one exists, else the configured
// base_price — same resolution as ItemCurrentPrices/POSRepo.ResolveCurrentPrice,
// ut-docs#2260), the primary barcode (falling back to any barcode, then
// the SKU), and whether the item is weighed, so a weighed item's label can
// show its unit price ("£x.xx per kg", Price Marking Order 2004 — ut-docs#3343).
// A weighed item's quantity is always kilograms regardless of its own
// `items.unit` text (the same convention `internal/ui/buttons.go`'s
// embedded-weight decode relies on) — the suffix is the fixed word "kg",
// never `items.unit` verbatim, which review found is "each" on every
// catalog-imported weighed item (`import_page.go`) and on every
// hand-entered one too (the catalog form's unit field has no link to the
// Sold-by-weight checkbox and defaults to "each").
// Without the price part, a printed shelf label could disagree with what the
// till actually charges whenever a scheduled/promotional price_history row
// is active — worse than the same gap on a screen tile (ut-docs#2228/#2258),
// since a physical label persists after the promotion starts or ends.
// It also carries is_weighed and the pre-pack net quantity (ut-docs#3391)
// so the label can show a unit price.
func (r *CatalogRepo) GetItemLabel(ctx context.Context, itemID string) (ItemLabel, bool, error) {
	var l ItemLabel
	var sku string
	var weighed int
	err := r.db.QueryRowContext(ctx, `
SELECT i.name,
       COALESCE(
         (SELECT ph.price FROM price_history ph
          WHERE ph.item_id = i.id
            AND datetime(ph.starts_at) <= CURRENT_TIMESTAMP
            AND (ph.ends_at IS NULL OR datetime(ph.ends_at) > CURRENT_TIMESTAMP)
          ORDER BY datetime(ph.starts_at) DESC, ph.rowid DESC LIMIT 1),
         i.base_price
       ),
       COALESCE(i.sku, ''),
       i.is_weighed, i.net_quantity_value, i.net_quantity_unit
FROM items i WHERE i.id = ?`, itemID).
		Scan(&l.Name, &l.PriceMinor, &sku, &weighed, &l.NetQuantityValue, &l.NetQuantityUnit)
	l.IsWeighed = weighed != 0
	if err == sql.ErrNoRows {
		return ItemLabel{}, false, nil
	}
	if err != nil {
		return ItemLabel{}, false, fmt.Errorf("item label: %w", err)
	}
	_ = r.db.QueryRowContext(ctx, `
SELECT barcode FROM item_barcodes WHERE item_id = ?
ORDER BY is_primary DESC LIMIT 1`, itemID).Scan(&l.Code)
	if l.Code == "" {
		l.Code = stripRetireMangle(itemID, sku)
	}
	return l, true, nil
}

// ItemExists reports whether an item row exists (any active state).
func (r *CatalogRepo) ItemExists(ctx context.Context, itemID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM items WHERE id = ?`, itemID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (r *CatalogRepo) ListItems(ctx context.Context) ([]catalogtypes.ItemInput, error) {
	// COALESCE(sku, '') — ut-docs#1176: sku is nullable (no real SKU stores
	// NULL, not a UUID), and itm.SKU below is a plain string, so scanning a
	// NULL directly would error on every item that has no real SKU.
	rows, err := r.db.QueryContext(ctx, `SELECT id, COALESCE(sku, ''), name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed, is_sample_data, stock_untracked, age_restricted, item_type, color, net_quantity_value, net_quantity_unit FROM items WHERE is_active = 1 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []catalogtypes.ItemInput
	for rows.Next() {
		var itm catalogtypes.ItemInput
		var tax, cat, brand, desc, color, nqUnit sql.NullString
		var nqValue sql.NullInt64
		if err := rows.Scan(&itm.ID, &itm.SKU, &itm.Name, &desc, &cat, &brand, &itm.Unit, &itm.BasePrice, &tax, &itm.IsActive, &itm.IsWeighed, &itm.IsSampleData, &itm.StockUntracked, &itm.AgeRestricted, &itm.ItemType, &color, &nqValue, &nqUnit); err != nil {
			return nil, err
		}
		setNetQuantity(&itm, nqValue, nqUnit)
		if desc.Valid {
			itm.Description = desc.String
		}
		if tax.Valid {
			itm.TaxCodeID = &tax.String
		}
		if cat.Valid {
			itm.CategoryID = &cat.String
		}
		if brand.Valid {
			itm.BrandID = &brand.String
		}
		if color.Valid {
			itm.Color = color.String
		}
		out = append(out, itm)
	}
	return out, rows.Err()
}

// ItemBarcodes returns each active item's barcodes (primary first), keyed by
// item id — so the catalog page can SHOW what's attached to an item.
func (r *CatalogRepo) ItemBarcodes(ctx context.Context) (map[string][]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT item_id, barcode FROM item_barcodes ORDER BY is_primary DESC, barcode`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, bc string
		if err := rows.Scan(&id, &bc); err != nil {
			return nil, err
		}
		out[id] = append(out[id], bc)
	}
	return out, rows.Err()
}

// VariantView is one variant shown on the catalog page (with its own barcode,
// if any — variants can each carry a barcode).
type VariantView struct {
	ID         string
	Name       string
	Barcode    string
	PriceMinor int64
	// SKU is the variant's own SKU (ut-docs#2209) — populated by
	// ItemVariantsFor (not ItemVariants, which has no caller needing it) so
	// the sale-screen variant picker can tell a genuinely codeless variant
	// (no barcode AND no SKU — can never be resolved at sale time) from one
	// that only lacks a barcode, mirroring GetVariantLabel's own
	// barcode-else-SKU "resolvable code" fallback. Always already trimmed
	// (ut-docs#2247) — a whitespace-only sku reads as "" here, same as a
	// NULL one, so sellableVariants (the only consumer of this struct)
	// sees the codeless signal without re-trimming. The catalog-admin
	// codeless badge (web/ui/partials/catalog_variants.html) does NOT read
	// this struct — it renders from VariantEditView (VariantsForItem,
	// below), which carries its own matching TRIM.
	SKU string
}

// ItemVariants returns each active item's variants (with each variant's primary
// barcode), keyed by item id.
func (r *CatalogRepo) ItemVariants(ctx context.Context) (map[string][]VariantView, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT v.item_id, v.id, v.name, v.price,
       COALESCE((SELECT b.barcode FROM variant_barcodes b WHERE b.variant_id = v.id
                 ORDER BY b.is_primary DESC, b.barcode LIMIT 1), '')
FROM item_variants v
WHERE v.is_active = 1
ORDER BY v.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]VariantView{}
	for rows.Next() {
		var itemID string
		var v VariantView
		if err := rows.Scan(&itemID, &v.ID, &v.Name, &v.PriceMinor, &v.Barcode); err != nil {
			return nil, err
		}
		out[itemID] = append(out[itemID], v)
	}
	return out, rows.Err()
}

// GetItem loads ONE item row — the single-row counterpart to ListItems
// (identical column set and scan logic, filtered to one id) for the
// row-level re-render after a catalog mutation (ut-docs#1363). Deliberately
// no is_active filter: callers only ever fetch an item they just
// created/updated, and the deactivate path needs the miss/hit distinction
// from the bool, not an active-only view. A missing id is (zero, false,
// nil), not an error.
func (r *CatalogRepo) GetItem(ctx context.Context, itemID string) (catalogtypes.ItemInput, bool, error) {
	return getItemExec(ctx, r.db, itemID)
}

// getItemExec is GetItem's actual logic, generalized over the execer
// interface (see ensureInventoryRowExec) so UpdateItemReturningWasActive can
// run the same read against a caller-held *sql.Tx instead of the repo's
// *sql.DB.
func getItemExec(ctx context.Context, ex execer, itemID string) (catalogtypes.ItemInput, bool, error) {
	var itm catalogtypes.ItemInput
	var tax, cat, brand, desc, color, nqUnit sql.NullString
	var nqValue sql.NullInt64
	err := ex.QueryRowContext(ctx, `SELECT id, COALESCE(sku, ''), name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed, is_sample_data, stock_untracked, age_restricted, item_type, color, net_quantity_value, net_quantity_unit FROM items WHERE id = ?`, itemID).
		Scan(&itm.ID, &itm.SKU, &itm.Name, &desc, &cat, &brand, &itm.Unit, &itm.BasePrice, &tax, &itm.IsActive, &itm.IsWeighed, &itm.IsSampleData, &itm.StockUntracked, &itm.AgeRestricted, &itm.ItemType, &color, &nqValue, &nqUnit)
	setNetQuantity(&itm, nqValue, nqUnit)
	if errors.Is(err, sql.ErrNoRows) {
		return catalogtypes.ItemInput{}, false, nil
	}
	if err != nil {
		return catalogtypes.ItemInput{}, false, fmt.Errorf("get item: %w", err)
	}
	if desc.Valid {
		itm.Description = desc.String
	}
	if tax.Valid {
		itm.TaxCodeID = &tax.String
	}
	if cat.Valid {
		itm.CategoryID = &cat.String
	}
	if brand.Valid {
		itm.BrandID = &brand.String
	}
	if color.Valid {
		itm.Color = color.String
	}
	return itm, true, nil
}

// setNetQuantity copies a scanned net_quantity_value/net_quantity_unit pair
// onto itm (nil when NULL).
func setNetQuantity(itm *catalogtypes.ItemInput, v sql.NullInt64, u sql.NullString) {
	if v.Valid {
		n := v.Int64
		itm.NetQuantityValue = &n
	}
	if u.Valid {
		s := u.String
		itm.NetQuantityUnit = &s
	}
}

// ErrInvalidNetQuantity is returned for a net-quantity pair that is not
// both-unset or a positive value with a g/ml/ea unit (ut-docs#3391).
var ErrInvalidNetQuantity = errors.New("invalid net quantity")

// ErrInvalidItemType (ut-docs#4214): an items.item_type outside
// catalogtypes' closed vocabulary (standard, gift_voucher).
var ErrInvalidItemType = errors.New("invalid item type")

// ItemBarcodesFor returns ONE item's barcodes (primary first, then by
// code) — the single-item counterpart to ItemBarcodes, same ordering
// contract, for the row-level re-render (ut-docs#1363).
func (r *CatalogRepo) ItemBarcodesFor(ctx context.Context, itemID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT barcode FROM item_barcodes WHERE item_id = ? ORDER BY is_primary DESC, barcode`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var bc string
		if err := rows.Scan(&bc); err != nil {
			return nil, err
		}
		out = append(out, bc)
	}
	return out, rows.Err()
}

// ItemIDForVariant resolves a variant to its parent item id — the
// row-level re-render after a variant mutation needs the ITEM whose
// summary line changed, and the variant-deactivate form doesn't carry it
// (ut-docs#1363). No is_active filter: a just-deactivated variant still
// has a row, and its parent's summary is exactly what needs refreshing.
func (r *CatalogRepo) ItemIDForVariant(ctx context.Context, variantID string) (string, bool, error) {
	var itemID string
	err := r.db.QueryRowContext(ctx, `SELECT item_id FROM item_variants WHERE id = ?`, variantID).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("item id for variant: %w", err)
	}
	return itemID, true, nil
}

// HasActiveVariants reports whether the item has any active variant — the
// ADR-0043 "stocked per variant" test the cloud adjust_stock directive uses
// to refuse an item-level adjustment (ut-docs#3643). Unlike
// ItemIDsWithVariants it ignores SKUs/barcodes: any active variant counts.
// An unknown item has none.
func (r *CatalogRepo) HasActiveVariants(ctx context.Context, itemID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM item_variants WHERE item_id = ? AND is_active = 1)`, itemID).Scan(&n); err != nil {
		return false, fmt.Errorf("has active variants: %w", err)
	}
	return n == 1, nil
}

// ItemIDForBarcode resolves an attached barcode to the item whose catalog
// row shows it — directly for an item barcode, via the parent item for a
// variant barcode (ut-docs#1363; called BEFORE DeleteBarcode so the row
// can still be found). Same exact-first-then-canonical resolution as
// BarcodeExists/DeleteBarcode (ut-docs#948 F6) so this names the row the
// delete will actually touch.
func (r *CatalogRepo) ItemIDForBarcode(ctx context.Context, barcode string) (string, bool, error) {
	id, ok, err := r.itemIDForBarcodeExact(ctx, barcode)
	if err != nil || ok {
		return id, ok, err
	}
	if canonical := r.canonicalBarcodeKey(ctx, barcode); canonical != barcode {
		return r.itemIDForBarcodeExact(ctx, canonical)
	}
	return "", false, nil
}

func (r *CatalogRepo) itemIDForBarcodeExact(ctx context.Context, barcode string) (string, bool, error) {
	var itemID string
	err := r.db.QueryRowContext(ctx, `SELECT item_id FROM item_barcodes WHERE barcode = ?`, barcode).Scan(&itemID)
	if err == nil {
		return itemID, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("item id for barcode: %w", err)
	}
	err = r.db.QueryRowContext(ctx, `
SELECT v.item_id FROM variant_barcodes b
JOIN item_variants v ON v.id = b.variant_id
WHERE b.barcode = ?`, barcode).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("item id for barcode: %w", err)
	}
	return itemID, true, nil
}

// HasActiveItems reports whether ANY active item exists — the cheap
// existence probe the empty-state placeholder row hangs off after a
// deactivate (ut-docs#1363).
func (r *CatalogRepo) HasActiveItems(ctx context.Context) (bool, error) {
	var exists int
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM items WHERE is_active = 1)`).Scan(&exists); err != nil {
		return false, fmt.Errorf("has active items: %w", err)
	}
	return exists == 1, nil
}

// HasOtherActiveItems reports whether any active item EXCEPT itemID
// exists (ut-docs#1363): after an insert it decides whether the
// empty-state placeholder is in the DOM (the new item is the sole active
// item) and therefore whether the response may carry the placeholder's
// OOB delete — htmx logs a console error for an OOB delete with no
// matching element, so it can't just be emitted unconditionally.
func (r *CatalogRepo) HasOtherActiveItems(ctx context.Context, itemID string) (bool, error) {
	var exists int
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM items WHERE is_active = 1 AND id <> ?)`, itemID).Scan(&exists); err != nil {
		return false, fmt.Errorf("has other active items: %w", err)
	}
	return exists == 1, nil
}

// ItemVariantsFor returns ONE item's active variants (with each variant's
// primary barcode and its own SKU), name-ordered — the single-item
// counterpart to ItemVariants for the row-level re-render (ut-docs#1363).
// PriceMinor here is the variant's CONFIGURED price (item_variants.price),
// not necessarily what a sale charges today — the catalog admin grid
// (row_oob.go) needs exactly that so an operator edits the configured
// price, not a transient promotion. Money-facing sale-screen/kiosk
// callers that DISPLAY a price to the operator must use
// ItemVariantsForSale instead (ut-docs#2228); this method is still correct
// for the submit-time sellable-variant/membership check in
// resolveAndValidateModifiers, which never reads .PriceMinor. SKU is
// included so a caller can filter out a variant with no resolvable code
// (see VariantView.SKU's doc comment).
func (r *CatalogRepo) ItemVariantsFor(ctx context.Context, itemID string) ([]VariantView, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT v.id, v.name, v.price, TRIM(COALESCE(v.sku, '')),
       COALESCE((SELECT b.barcode FROM variant_barcodes b WHERE b.variant_id = v.id
                 ORDER BY b.is_primary DESC, b.barcode LIMIT 1), '')
FROM item_variants v
WHERE v.is_active = 1 AND v.item_id = ?
ORDER BY v.name`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VariantView
	for rows.Next() {
		var v VariantView
		if err := rows.Scan(&v.ID, &v.Name, &v.PriceMinor, &v.SKU, &v.Barcode); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ItemVariantsForSale is ItemVariantsFor's sale-screen/kiosk-picker
// counterpart (ut-docs#2228): identical shape, ordering and active-only
// filter, except PriceMinor is the variant's CURRENT EFFECTIVE price — an
// active price_history row when one exists, else the configured
// item_variants.price — the exact same resolution POSRepo.resolvePrice /
// ResolveCurrentPrice applies when the basket actually prices this variant
// (internal/data/pos_repo.go). Without this, a variant picker rendered
// from plain ItemVariantsFor can show one price while the line that gets
// added charges another whenever a scheduled/promotional price_history row
// is active — the picker is where an operator reads a price as a quote to
// the customer, so getting it wrong there is worse than the same gap on a
// sale-screen tile. The price_history lookup is a correlated subquery
// inside this one query (one round trip, same "batched not per-variant"
// shape as resolveScanBarcodeTiers above), not a query per variant.
func (r *CatalogRepo) ItemVariantsForSale(ctx context.Context, itemID string) ([]VariantView, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT v.id, v.name,
       COALESCE(
         (SELECT ph.price FROM price_history ph
          WHERE ph.variant_id = v.id
            AND datetime(ph.starts_at) <= CURRENT_TIMESTAMP
            AND (ph.ends_at IS NULL OR datetime(ph.ends_at) > CURRENT_TIMESTAMP)
          ORDER BY datetime(ph.starts_at) DESC, ph.rowid DESC LIMIT 1),
         v.price
       ),
       TRIM(COALESCE(v.sku, '')),
       COALESCE((SELECT b.barcode FROM variant_barcodes b WHERE b.variant_id = v.id
                 ORDER BY b.is_primary DESC, b.barcode LIMIT 1), '')
FROM item_variants v
WHERE v.is_active = 1 AND v.item_id = ?
ORDER BY v.name`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VariantView
	for rows.Next() {
		var v VariantView
		if err := rows.Scan(&v.ID, &v.Name, &v.PriceMinor, &v.SKU, &v.Barcode); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ItemIDsWithVariants reports which of the given item IDs have at least one
// active, SELLABLE variant — one batch query, not N+1, mirroring
// ModifierRepo.ItemIDsWithModifiers exactly (ut-docs#2209): the sale-screen
// button grid and the kiosk browse grid each need to know, for a whole page
// of tiles at once, whether tapping a tile should open the variant/modifier
// picker first instead of adding straight to the basket at the parent
// item's base price. Items with no such variant are simply absent from the
// returned set (not present == false).
//
// "Sellable" here MUST mean exactly what pages.sellableVariants means —
// active AND carrying a resolvable code (a variant barcode, else a SKU).
// DO NOT relax this to a bare is_active check (ut-docs#2209 review,
// blocker 2). These two predicates decide different halves of the same
// interaction: this one decides whether the TILE opens the picker,
// sellableVariants decides what the picker OFFERS. When they disagreed,
// an item whose variants were all codeless opened a picker with no variant
// fieldset and a live "Add to cart" button, and submitting it added the
// PARENT base price — the original money defect, now wearing a dialog that
// looks like it asked the question. That shape is reachable on real
// installs: item_variants.sku is nullable, CreateVariant has only
// auto-generated SKUs since ut-docs#1900, and no migration backfills the
// older rows.
//
// TRIM(COALESCE(v.sku, ”)) — ut-docs#2247: a whitespace-only sku is not a
// resolvable code (nothing you can scan or type matches it), so it counts
// as codeless here exactly as migration 028/backfillCodelessSyncedVariants
// already treat it, not "has a code" as a bare COALESCE used to read it.
func (r *CatalogRepo) ItemIDsWithVariants(ctx context.Context, itemIDs []string) (map[string]bool, error) {
	result := map[string]bool{}
	if len(itemIDs) == 0 {
		return result, nil
	}
	placeholders, args := inPlaceholders(itemIDs)
	query := `
SELECT DISTINCT v.item_id
FROM item_variants v
WHERE v.is_active = 1
  AND (TRIM(COALESCE(v.sku, '')) <> ''
       OR EXISTS (SELECT 1 FROM variant_barcodes b WHERE b.variant_id = v.id))
  AND v.item_id IN (` + placeholders + `)`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("item ids with variants: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan item id with variants: %w", err)
		}
		result[id] = true
	}
	return result, rows.Err()
}

// ItemCategoryIDs returns each listed item's category id ("" for an item with
// no category), for the set_category_item_order cloud directive (ut-docs#3105,
// manage-shop contract §3.14): one batched read so the hook can refuse an
// unknown item or one in another category before anything is written. An id
// with no items row (active or not) is absent from the map. Chunked like the
// other id-set lookups.
func (r *CatalogRepo) ItemCategoryIDs(ctx context.Context, itemIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(itemIDs))
	for _, chunk := range ChunkStrings(itemIDs, IDChunkSize) {
		placeholders, args := inPlaceholders(chunk)
		rows, err := r.db.QueryContext(ctx, `SELECT id, COALESCE(category_id, '') FROM items WHERE id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("item category ids: %w", err)
		}
		for rows.Next() {
			var id, cat string
			if err := rows.Scan(&id, &cat); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan item category id: %w", err)
			}
			out[id] = cat
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("item category ids: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// ItemCurrentPrices is ItemVariantsForSale's item-level counterpart
// (ut-docs#2258): for the given item ids, returns each item's CURRENT
// EFFECTIVE price — an active price_history row when one exists, else the
// item's configured base_price — keyed by item id. The sale-screen
// shortcut grid (ui.ButtonStore.Load) and the kiosk browse grid
// (loadShopItems) both render a tile price straight from raw base_price
// today, the identical pre-existing gap ut-docs#2228 fixed for the variant
// picker: a scheduled/promotional price_history row is invisible on the
// tile until the item is actually added to the basket, which then charges
// a different price. One batched query (a correlated subquery per row
// over the whole id set), not one query per item — the N+1 risk ut-docs#2228's
// own review flagged for exactly this follow-up.
//
// Deliberately no `is_active` filter here (ut-docs#2258 review, N2), unlike
// ResolveCurrentPrice's own item-price fallback query: every caller today
// (ButtonStore.Load's LoadButtons join, loadShopItems' already-active
// ListItems, the suggestions chip's already-active SuggestForBasket) either
// already filters to active items upstream or doesn't filter at all for the
// row it's replacing — this stays consistent with the raw price each
// caller already had, rather than introducing a NEW filter no existing
// caller applied. (ut-docs#2281: LoadButtons' own join now filters
// is_active=1 too, so ButtonStore.Load is "already-active" same as the
// other two callers listed here.)
//
// An id absent from the returned map had no matching `items` row (unknown
// id, or the caller passed an id for an item that no longer exists) —
// callers must fall back to their own already-loaded base_price for those,
// same "absent == not found" contract as ItemIDsWithVariants.
func (r *CatalogRepo) ItemCurrentPrices(ctx context.Context, itemIDs []string) (map[string]int64, error) {
	result := map[string]int64{}
	if len(itemIDs) == 0 {
		return result, nil
	}
	placeholders, args := inPlaceholders(itemIDs)
	query := `
SELECT i.id,
       COALESCE(
         (SELECT ph.price FROM price_history ph
          WHERE ph.item_id = i.id
            AND datetime(ph.starts_at) <= CURRENT_TIMESTAMP
            AND (ph.ends_at IS NULL OR datetime(ph.ends_at) > CURRENT_TIMESTAMP)
          ORDER BY datetime(ph.starts_at) DESC, ph.rowid DESC LIMIT 1),
         i.base_price
       )
FROM items i
WHERE i.id IN (` + placeholders + `)`
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("item current prices: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var price int64
		if err := rows.Scan(&id, &price); err != nil {
			return nil, fmt.Errorf("scan item current price: %w", err)
		}
		result[id] = price
	}
	return result, rows.Err()
}

// VariantEditView is one variant in the item's edit panel: everything the
// operator can change, including inactive variants (so they can be
// reactivated) and every barcode attached to the variant.
type VariantEditView struct {
	ID         string
	Name       string
	SKU        string
	PriceMinor int64
	CostMinor  int64 // cost price, 0 = unset (margin report input)
	IsActive   bool
	Barcodes   []string
	// UpdatedAt is the variant's updated_at as read (ut-docs#3606): the
	// variant form sends it back as the write-through's base_updated_at.
	UpdatedAt string
	// GalleryCount is how many pictures of its own the variant has
	// (item_images role 'variant', ut-docs#7101); 0 = none.
	GalleryCount int
}

// VariantLabel is what a shelf/product label needs for ONE variant: the
// composed display name, the variant's own price, its scannable code
// (primary variant barcode, else the variant SKU), and whether the PARENT
// item is weighed (ut-docs#3343 review finding 2) — a variant has no
// is_weighed of its own, but the POS prices it by weight whenever its
// parent item is (internal/data/pos_repo.go's variant-sale queries select
// i.is_weighed), so its label needs the same per-kg suffix as a plain item.
type VariantLabel struct {
	Name       string
	PriceMinor int64
	Code       string
	IsWeighed  bool
}

// GetVariantLabel loads a variant's label data (item name + variant name)
// and its CURRENT effective price (an active price_history row when one
// exists, else the configured item_variants.price — same resolution as
// ItemVariantsForSale/POSRepo.ResolveCurrentPrice, ut-docs#2260); see
// GetItemLabel's doc comment for why a printed label needs this.
func (r *CatalogRepo) GetVariantLabel(ctx context.Context, variantID string) (VariantLabel, bool, error) {
	var l VariantLabel
	var itemName, vName, sku string
	var weighed int
	err := r.db.QueryRowContext(ctx, `
SELECT i.name, v.name, TRIM(COALESCE(v.sku, '')),
       COALESCE(
         (SELECT ph.price FROM price_history ph
          WHERE ph.variant_id = v.id
            AND datetime(ph.starts_at) <= CURRENT_TIMESTAMP
            AND (ph.ends_at IS NULL OR datetime(ph.ends_at) > CURRENT_TIMESTAMP)
          ORDER BY datetime(ph.starts_at) DESC, ph.rowid DESC LIMIT 1),
         v.price
       ),
       COALESCE((SELECT b.barcode FROM variant_barcodes b WHERE b.variant_id = v.id
                 ORDER BY b.is_primary DESC, b.barcode LIMIT 1), ''),
       i.is_weighed
FROM item_variants v JOIN items i ON i.id = v.item_id
WHERE v.id = ?`, variantID).Scan(&itemName, &vName, &sku, &l.PriceMinor, &l.Code, &weighed)
	l.IsWeighed = weighed != 0
	if err == sql.ErrNoRows {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	l.Name = strings.TrimSpace(itemName + " " + vName)
	if l.Code == "" {
		l.Code = stripRetireMangle(variantID, sku)
	}
	return l, true, nil
}

// VariantsForItem returns ALL of one item's variants (active and retired)
// with their barcodes — the catalog's per-item edit panel, including the
// variant edit form's own Price field.
//
// PriceMinor is the variant's CURRENT EFFECTIVE price (ut-docs#2314): an
// active price_history row when one exists, else the configured
// item_variants.price — same resolution GetVariantLabel/ItemVariantsForSale
// already apply (ut-docs#2260/#2228), so an operator opening the edit form
// sees (and, if they don't touch the field, round-trips unchanged) what the
// till actually charges today, not a stale configured price a scheduled or
// promotional price_history row has already overridden. Deliberately not
// filtered to active variants (unlike ItemVariantsForSale) — this method's
// own contract above returns retired variants too, for reactivation.
func (r *CatalogRepo) VariantsForItem(ctx context.Context, itemID string) ([]VariantEditView, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT v.id, v.name, TRIM(COALESCE(v.sku, '')),
       COALESCE(
         (SELECT ph.price FROM price_history ph
          WHERE ph.variant_id = v.id
            AND datetime(ph.starts_at) <= CURRENT_TIMESTAMP
            AND (ph.ends_at IS NULL OR datetime(ph.ends_at) > CURRENT_TIMESTAMP)
          ORDER BY datetime(ph.starts_at) DESC, ph.rowid DESC LIMIT 1),
         v.price
       ),
       COALESCE(v.cost_price, 0), v.is_active, COALESCE(v.updated_at, '')
FROM item_variants v WHERE v.item_id = ? ORDER BY v.is_active DESC, v.name`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VariantEditView
	byID := map[string]int{}
	for rows.Next() {
		var v VariantEditView
		if err := rows.Scan(&v.ID, &v.Name, &v.SKU, &v.PriceMinor, &v.CostMinor, &v.IsActive, &v.UpdatedAt); err != nil {
			return nil, err
		}
		v.SKU = stripRetireMangle(v.ID, v.SKU)
		byID[v.ID] = len(out)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	grows, err := r.db.QueryContext(ctx,
		`SELECT variant_id, COUNT(*) FROM item_images WHERE item_id = ? AND role = 'variant' GROUP BY variant_id`, itemID)
	if err != nil {
		return nil, err
	}
	defer grows.Close()
	for grows.Next() {
		var vid string
		var n int
		if err := grows.Scan(&vid, &n); err != nil {
			return nil, err
		}
		if i, ok := byID[vid]; ok {
			out[i].GalleryCount = n
		}
	}
	if err := grows.Err(); err != nil {
		return nil, err
	}
	brows, err := r.db.QueryContext(ctx, `
SELECT b.variant_id, b.barcode FROM variant_barcodes b
JOIN item_variants v ON v.id = b.variant_id
WHERE v.item_id = ? ORDER BY b.is_primary DESC, b.barcode`, itemID)
	if err != nil {
		return nil, err
	}
	defer brows.Close()
	for brows.Next() {
		var vid, bc string
		if err := brows.Scan(&vid, &bc); err != nil {
			return nil, err
		}
		if i, ok := byID[vid]; ok {
			out[i].Barcodes = append(out[i].Barcodes, bc)
		}
	}
	return out, brows.Err()
}

// ItemBarcode is one whole-item barcode row for the edit panel.
type ItemBarcode struct {
	Barcode   string
	IsPrimary bool
}

// BarcodesForItem returns one item's own (whole-item) barcodes.
func (r *CatalogRepo) BarcodesForItem(ctx context.Context, itemID string) ([]ItemBarcode, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT barcode, is_primary FROM item_barcodes WHERE item_id = ?
ORDER BY is_primary DESC, barcode`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ItemBarcode
	for rows.Next() {
		var b ItemBarcode
		if err := rows.Scan(&b.Barcode, &b.IsPrimary); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ItemNumberOnly is a minimal item projection — id, SKU, name — for the
// ut-docs#1356 "backfill barcodes from SKU" bulk action's preview list. Not
// reused from ItemLabel (name/price/code) or catalogtypes.ItemInput (the
// full item row): both carry fields this candidate list never needs and
// ItemLabel's Code is specifically "primary barcode falling back to SKU",
// the opposite of what this query selects FOR (items with NO barcode).
type ItemNumberOnly struct {
	ID   string
	SKU  string
	Name string
}

// ItemsWithoutBarcode returns active items that carry a non-empty SKU/item
// number but no row in item_barcodes at all — the candidate set for
// ut-docs#1356's bulk "backfill barcodes from SKU" action, ordered by name
// for a stable, operator-readable preview. Variant-only barcode gaps are
// out of scope (the feature backfills item numbers, not variant SKUs).
func (r *CatalogRepo) ItemsWithoutBarcode(ctx context.Context) ([]ItemNumberOnly, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT i.id, i.sku, i.name
FROM items i
WHERE i.is_active = 1
  AND COALESCE(i.sku, '') != ''
  AND NOT EXISTS (SELECT 1 FROM item_barcodes b WHERE b.item_id = i.id)
ORDER BY i.name
`)
	if err != nil {
		return nil, fmt.Errorf("items without barcode: %w", err)
	}
	defer rows.Close()
	var out []ItemNumberOnly
	for rows.Next() {
		var it ItemNumberOnly
		if err := rows.Scan(&it.ID, &it.SKU, &it.Name); err != nil {
			return nil, fmt.Errorf("items without barcode: scan: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// BarcodeOwner is a read-only lookup for whether barcode is already
// assigned to an item or variant — checking both item_barcodes and
// variant_barcodes, same two tables ensureBarcodeAvailable checks inside
// AddBarcode's transaction. Deliberately NOT that function: this is for the
// ut-docs#1356 backfill preview's dry run, which must never hold AddBarcode's
// write lock (or run inside any transaction at all) just to show an
// operator what WOULD happen — ensureBarcodeAvailable's locking semantics
// stay exactly as they are, load-bearing for the real write path (see its
// own doc comment). Being non-transactional, the result is a snapshot, not
// a guarantee: the commit endpoint re-derives fresh against current data
// rather than trusting a preview built from this.
func (r *CatalogRepo) BarcodeOwner(ctx context.Context, barcode string) (targetType, targetID string, found bool, err error) {
	var itemID string
	scanErr := r.db.QueryRowContext(ctx, `SELECT item_id FROM item_barcodes WHERE barcode = ?`, barcode).Scan(&itemID)
	if scanErr == nil {
		return "item", itemID, true, nil
	}
	if !errors.Is(scanErr, sql.ErrNoRows) {
		return "", "", false, fmt.Errorf("barcode owner: %w", scanErr)
	}
	var variantID string
	scanErr = r.db.QueryRowContext(ctx, `SELECT variant_id FROM variant_barcodes WHERE barcode = ?`, barcode).Scan(&variantID)
	if scanErr == nil {
		return "variant", variantID, true, nil
	}
	if !errors.Is(scanErr, sql.ErrNoRows) {
		return "", "", false, fmt.Errorf("barcode owner: %w", scanErr)
	}
	return "", "", false, nil
}

// DeleteBarcode detaches a barcode wherever it is attached (item or variant).
// Fixing a mis-scanned or reassigned code is a normal back-office task.
//
// ut-docs#2247: removing a variant's last barcode can turn it codeless the
// moment this runs, if that variant also has no SKU — migration 028 only
// backfills at migration time, so this is a live post-upgrade path that can
// still produce a codeless variant. The catalog-admin badge
// (catalog.variant_codeless_hint) already covers this case (it's keyed off
// the variant's current state, not a one-time migration flag), so no
// further guard is needed here — this comment exists only so the badge's
// scope isn't mistaken for stale/pre-migration-only coverage.
//
// Same exact-first-then-canonical strategy as BarcodeExists (ut-docs#948
// F6), and for the same reason: deleting by the code exactly as given must
// not be shadowed by a canonicalisation that would target a different
// (embedded-data) key an explicit-type escape-hatch row was never stored
// under.
//
// Deliberately asymmetric with the scan path (ADR-0059 §6, ut-docs#958),
// not an inconsistency to fix: ResolveScanLine resolves the rare collision
// case canonical-first, because a genuine embedded-data decode (weight/
// price, hence money) must never be shadowed by an incidental raw-code
// match. Delete/exists stay exact-first here because acting on the code a
// caller actually named must never redirect to a DIFFERENT, unrelated
// item's row — a data-loss risk unifying the two orderings would trade the
// rare collision bug for. See ADR-0059 §6 and
// TestScanDeleteExists_CollisionResolutionIsDeliberatelyAsymmetric
// (internal/data/pos_repo_scanline_test.go) for the full analysis and the
// test pinning both properties together.
func (r *CatalogRepo) DeleteBarcode(ctx context.Context, barcode string) error {
	deleted, err := r.deleteBarcodeExact(ctx, barcode)
	if err != nil || deleted {
		return err
	}
	if canonical := r.canonicalBarcodeKey(ctx, barcode); canonical != barcode {
		_, err := r.deleteBarcodeExact(ctx, canonical)
		return err
	}
	return nil
}

// deleteBarcodeExact deletes barcode exactly as given and reports whether
// any row was actually removed, so DeleteBarcode knows whether to fall back
// to the canonical key.
func (r *CatalogRepo) deleteBarcodeExact(ctx context.Context, barcode string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM item_barcodes WHERE barcode = ?`, barcode)
	if err != nil {
		return false, err
	}
	itemRows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	res, err = r.db.ExecContext(ctx, `DELETE FROM variant_barcodes WHERE barcode = ?`, barcode)
	if err != nil {
		return false, err
	}
	variantRows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return itemRows+variantRows > 0, nil
}

// FindOrCreateTaxCode returns the id of a tax_codes row matching the given
// (rate, takeaway rate) pair, creating one if none exists (ut-docs#512:
// catalog import groups items onto tax codes by pair, never one per item).
// takeawayBP is nil when the source carries no distinct takeaway rate — a
// pinned rate, no tax.rate.ask override needed for this code. Idempotent by
// (rate, takeaway) pair: re-running an import must not create duplicate tax
// codes, the same idempotency principle as the rest of catalog import.
func (r *CatalogRepo) FindOrCreateTaxCode(ctx context.Context, rateBP int, takeawayBP *int) (string, bool, error) {
	return findOrCreateTaxCodeExec(ctx, r.db, rateBP, takeawayBP)
}

// FindOrCreateTaxCodeTx is FindOrCreateTaxCode inside the caller's
// transaction (ADR-0161) — one rule for both import paths.
func (r *CatalogRepo) FindOrCreateTaxCodeTx(ctx context.Context, tx *sql.Tx, rateBP int, takeawayBP *int) (string, bool, error) {
	return findOrCreateTaxCodeExec(ctx, tx, rateBP, takeawayBP)
}

func findOrCreateTaxCodeExec(ctx context.Context, ex execer, rateBP int, takeawayBP *int) (string, bool, error) {
	// SQLite: `= NULL` never matches, `IS ?` with a nullable bound
	// parameter compares NULL-safely, so one query covers both shapes.
	find := func() (string, error) {
		var id string
		err := ex.QueryRowContext(ctx, `
SELECT id FROM tax_codes
WHERE rate_basis_points = ? AND takeaway_rate_basis_points IS ?
ORDER BY id LIMIT 1`, rateBP, nullableIntPtr(takeawayBP)).Scan(&id)
		return id, err
	}
	id, err := find()
	if err == nil {
		return id, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, fmt.Errorf("find tax code: %w", err)
	}
	// Named deterministically and human-readably, so a manager looking at
	// the tax-code list later understands where the row came from. Two
	// different pairs can never generate the same name, but the UNIQUE
	// name constraint can still trip on a pre-existing manual code or a
	// concurrent import creating the identical pair — retry the lookup
	// before giving up, rather than failing a row that has a valid answer.
	name := fmt.Sprintf("Imported %s%%", taxrate.FormatPercent(rateBP))
	if takeawayBP != nil {
		name = fmt.Sprintf("Imported %s%% (takeaway %s%%)", taxrate.FormatPercent(rateBP), taxrate.FormatPercent(*takeawayBP))
	}
	id = uuid.NewString()
	_, insErr := ex.ExecContext(ctx, `
INSERT INTO tax_codes (id, name, rate_basis_points, takeaway_rate_basis_points, is_active)
VALUES (?, ?, ?, ?, 1)`, id, name, rateBP, nullableIntPtr(takeawayBP))
	if insErr == nil {
		return id, true, nil
	}
	if id, err := find(); err == nil {
		return id, false, nil
	}
	return "", false, fmt.Errorf("create tax code: %w", insErr)
}

// TaxCodeView is one active tax code as listed for a plugin settings editor
// (ut-docs#190's takeaway-rate-overrides UI): the dine-in rate to show
// alongside an override input, and any pinned takeaway rate to suggest as a
// placeholder. JSON tags (ut-docs#655) follow this payload's existing
// basis-point naming -- takeaway_rate_bp matches data.ExportRow's field of
// the same name; rate_bp (the dine-in rate) matches the sibling
// data.ExportSaleTaxLine.RateBP already in the same export payload -- now
// that ListAllTaxCodes' rows are ALSO marshaled as the wire payload for a
// dispatched export-type plugin (internal/pages/data_api.go). This type was
// never JSON-marshaled before #655, so adding tags changes no existing wire
// format.
type TaxCodeView struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	RateBP         int64  `json:"rate_bp"`
	TakeawayRateBP *int64 `json:"takeaway_rate_bp"`
	// IsActive is set by GetTaxCode/ListAllTaxCodes (ut-docs#259's tax-code
	// management UI, which needs to show and reactivate retired codes).
	// ListTaxCodes/FindOrCreateTaxCode leave it at its zero value (false) --
	// neither of their callers reads it, since ListTaxCodes only ever
	// returns already-active rows.
	IsActive bool `json:"is_active"`
}

// ListTaxCodes returns every active tax code, highest dine-in rate first
// (then name) — the set a shop owner picks from when entering a takeaway
// override per tax code (ut-docs#190). Inactive/retired codes are excluded;
// they're not a valid override target going forward.
func (r *CatalogRepo) ListTaxCodes(ctx context.Context) ([]TaxCodeView, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, name, rate_basis_points, takeaway_rate_basis_points
FROM tax_codes
WHERE is_active = 1
ORDER BY rate_basis_points DESC, name`)
	if err != nil {
		return nil, fmt.Errorf("list tax codes: %w", err)
	}
	defer rows.Close()
	var out []TaxCodeView
	for rows.Next() {
		var v TaxCodeView
		var takeaway sql.NullInt64
		if err := rows.Scan(&v.ID, &v.Name, &v.RateBP, &takeaway); err != nil {
			return nil, fmt.Errorf("scan tax code: %w", err)
		}
		if takeaway.Valid {
			tv := takeaway.Int64
			v.TakeawayRateBP = &tv
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tax codes: %w", err)
	}
	return out, nil
}

// CreateTaxCode adds a new, active tax code by hand (ut-docs#259's tax-code
// management UI) -- distinct from FindOrCreateTaxCode's import-driven
// (rate, takeaway) pair matching above, this always inserts. tax_codes.name
// is UNIQUE; a conflict is reported as ErrTaxCodeNameExists rather than a
// raw 500 so the handler can surface a validation message.
func (r *CatalogRepo) CreateTaxCode(ctx context.Context, name string, rateBP int, takeawayBP *int) (string, error) {
	return createTaxCode(ctx, r.db, name, rateBP, takeawayBP)
}

// CreateTaxCodeTx is CreateTaxCode inside the caller's transaction.
func (r *CatalogRepo) CreateTaxCodeTx(ctx context.Context, tx *sql.Tx, name string, rateBP int, takeawayBP *int) (string, error) {
	return createTaxCode(ctx, tx, name, rateBP, takeawayBP)
}

func createTaxCode(ctx context.Context, x execer, name string, rateBP int, takeawayBP *int) (string, error) {
	name, err := CheckSingleLineName(name)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	_, err = x.ExecContext(ctx, `
INSERT INTO tax_codes (id, name, rate_basis_points, takeaway_rate_basis_points, is_active)
VALUES (?, ?, ?, ?, 1)`, id, name, rateBP, nullableIntPtr(takeawayBP))
	if err != nil {
		if isUniqueViolation(err) {
			return "", ErrTaxCodeNameExists
		}
		return "", fmt.Errorf("create tax code: %w", err)
	}
	return id, nil
}

// UpdateTaxCode edits an existing tax code's name/rate/takeaway rate/active
// flag in one write (ut-docs#259) -- the SAME endpoint the manage-UI's
// activate/deactivate toggle uses (just isActive flipped, other fields
// resubmitted unchanged); there is no separate delete method since
// tax_codes.id is FK-referenced by items.tax_code_id (001_init.sql).
func (r *CatalogRepo) UpdateTaxCode(ctx context.Context, id, name string, rateBP int, takeawayBP *int, isActive bool) error {
	return updateTaxCode(ctx, r.db, id, name, rateBP, takeawayBP, isActive)
}

// UpdateTaxCodeTx is UpdateTaxCode inside the caller's transaction.
func (r *CatalogRepo) UpdateTaxCodeTx(ctx context.Context, tx *sql.Tx, id, name string, rateBP int, takeawayBP *int, isActive bool) error {
	return updateTaxCode(ctx, tx, id, name, rateBP, takeawayBP, isActive)
}

// TaxCodeRatesTx reads a tax code's dine-in and saved takeaway rate (nil =
// none) inside the caller's transaction; ErrTaxCodeNotFound for an unknown id.
func (r *CatalogRepo) TaxCodeRatesTx(ctx context.Context, tx *sql.Tx, id string) (rateBP int, takeawayBP *int, err error) {
	var takeaway sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT rate_basis_points, takeaway_rate_basis_points FROM tax_codes WHERE id = ?`, id).Scan(&rateBP, &takeaway)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, ErrTaxCodeNotFound
	}
	if err != nil {
		return 0, nil, fmt.Errorf("tax code rates: %w", err)
	}
	if takeaway.Valid {
		v := int(takeaway.Int64)
		takeawayBP = &v
	}
	return rateBP, takeawayBP, nil
}

func updateTaxCode(ctx context.Context, x execer, id, name string, rateBP int, takeawayBP *int, isActive bool) error {
	name, err := CheckSingleLineName(name)
	if err != nil {
		return err
	}
	res, err := x.ExecContext(ctx, `
UPDATE tax_codes SET name = ?, rate_basis_points = ?, takeaway_rate_basis_points = ?, is_active = ?
WHERE id = ?`, name, rateBP, nullableIntPtr(takeawayBP), boolToInt(isActive), id)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrTaxCodeNameExists
		}
		return fmt.Errorf("update tax code: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTaxCodeNotFound
	}
	return nil
}

// GetTaxCode looks up a single tax code by id, wrapping sql.ErrNoRows as
// ErrTaxCodeNotFound so the handler can respond 404 cleanly (ut-docs#259).
func (r *CatalogRepo) GetTaxCode(ctx context.Context, id string) (TaxCodeView, error) {
	var v TaxCodeView
	var takeaway sql.NullInt64
	var active int
	err := r.db.QueryRowContext(ctx, `
SELECT id, name, rate_basis_points, takeaway_rate_basis_points, is_active
FROM tax_codes WHERE id = ?`, id).Scan(&v.ID, &v.Name, &v.RateBP, &takeaway, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return TaxCodeView{}, ErrTaxCodeNotFound
	}
	if err != nil {
		return TaxCodeView{}, fmt.Errorf("get tax code: %w", err)
	}
	if takeaway.Valid {
		tv := takeaway.Int64
		v.TakeawayRateBP = &tv
	}
	v.IsActive = active == 1
	v.Name = stripRetireMangle(v.ID, v.Name)
	return v, nil
}

// ListAllTaxCodes returns every tax code, active and inactive alike --
// same ordering as ListTaxCodes, just without the WHERE is_active = 1
// filter, so the tax-code management UI (ut-docs#259) can show and
// reactivate a retired code. ListTaxCodes itself is UNCHANGED: it must keep
// excluding inactive codes, exactly as today, because the catalog page's
// tax-code select (web/ui/pages/catalog.html) depends on that.
func (r *CatalogRepo) ListAllTaxCodes(ctx context.Context) ([]TaxCodeView, error) {
	return listAllTaxCodes(ctx, r.db)
}

// ListAllTaxCodesTx is ListAllTaxCodes inside the caller's transaction.
func (r *CatalogRepo) ListAllTaxCodesTx(ctx context.Context, tx *sql.Tx) ([]TaxCodeView, error) {
	return listAllTaxCodes(ctx, tx)
}

func listAllTaxCodes(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}) ([]TaxCodeView, error) {
	rows, err := q.QueryContext(ctx, `
SELECT id, name, rate_basis_points, takeaway_rate_basis_points, is_active
FROM tax_codes
ORDER BY rate_basis_points DESC, name`)
	if err != nil {
		return nil, fmt.Errorf("list all tax codes: %w", err)
	}
	defer rows.Close()
	// Non-nil (ut-docs#655 review, mirroring #600 review finding F4 on
	// ExportRows): a nil slice marshals as JSON null, indistinguishable
	// from the export payload's "not declared"/"not granted" omission —
	// plugin-manifest.md promises []/empty (never null) for the
	// declared+granted-but-empty case.
	out := make([]TaxCodeView, 0)
	for rows.Next() {
		var v TaxCodeView
		var takeaway sql.NullInt64
		var active int
		if err := rows.Scan(&v.ID, &v.Name, &v.RateBP, &takeaway, &active); err != nil {
			return nil, fmt.Errorf("scan tax code: %w", err)
		}
		if takeaway.Valid {
			tv := takeaway.Int64
			v.TakeawayRateBP = &tv
		}
		v.IsActive = active == 1
		v.Name = stripRetireMangle(v.ID, v.Name)
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list all tax codes: %w", err)
	}
	return out, nil
}

// ExportRow is one catalog line for the CSV export (G22b — the
// anti-lock-in half of import: a shop can always take its data and leave).
// Columns are chosen so our own importer round-trips the file. JSON tags
// (ut-docs#600 review finding F1) match ADR-0051's interchange-format
// naming (price_minor etc.) now that this type is ALSO marshaled as the
// wire payload for a dispatched export-type plugin (internal/pages/
// data_api.go's exportRequestPayload.Items) — writeCatalogCSV
// (internal/pages/import_page.go) reads these fields directly by name, not
// via reflection/tags, so adding tags is safe for that existing consumer.
type ExportRow struct {
	Name        string `json:"name"`
	SKU         string `json:"sku"`
	Barcode     string `json:"barcode"` // primary barcode preferred, else any
	PriceMinor  int64  `json:"price_minor"`
	Category    string `json:"category"`
	Description string `json:"description"`
	IsWeighed   bool   `json:"is_weighed"`
	// Stock (ut-docs#600 review finding F5, known limitation): item-scoped
	// only (SUM(inventory.quantity) WHERE item_id = i.id) — a variant-
	// tracked item's stock lives on variant-scoped inventory rows
	// (item_id NULL, ADR-0043) and is NOT included here, unlike the same
	// payload's separate stock[] ledger (data.ExportStockRow), which IS
	// variant-aware since ut-docs#240. A plugin summing items[].Stock will
	// under-count a variant-tracked shop's true stock; stock[] is the
	// source of truth for stock levels, this field is catalog-export
	// convenience only.
	Stock    float64 `json:"stock"`
	IsActive bool    `json:"is_active"`
	// Tax pairing (ut-docs#512): HasTax when the item carries a tax code,
	// HasTakeaway additionally when that code has a distinct takeaway rate —
	// so export → import round-trips the (dine-in, takeaway) grouping.
	TaxRateBP      int  `json:"tax_rate_bp"`
	HasTax         bool `json:"has_tax"`
	TakeawayRateBP int  `json:"takeaway_rate_bp"`
	HasTakeaway    bool `json:"has_takeaway"`
	// Net quantity (ut-docs#3403): a pre-packed item's net content
	// (ut-docs#3391, items.net_quantity_value/net_quantity_unit — g, ml or
	// ea), so export → import round-trips it. Both nil (JSON null) when the
	// item has none configured; otherwise both set, as stored.
	NetQuantityValue *int64  `json:"net_quantity_value"`
	NetQuantityUnit  *string `json:"net_quantity_unit"`
	// AgeRestricted (ut-docs#3340/#3395) mirrors items.age_restricted — a
	// staff ID-check item, same shape as IsWeighed (plain NOT NULL column,
	// no has-pair needed).
	AgeRestricted bool `json:"age_restricted"`
	// ItemType (ut-docs#4214) mirrors items.item_type — "standard" or
	// "gift_voucher" — so export → import round-trips it.
	ItemType string `json:"item_type"`
	// ReorderLevel is items.reorder_level (0 = unset), additive to the
	// export.requested payload (ut-docs#2084).
	ReorderLevel int `json:"reorder_level"`
	// Tags are the item's tags in attach order (ADR-0246, ut-docs#7870),
	// additive to the export.requested payload. Never null: an item
	// without tags has [].
	Tags []string `json:"tags"`
}

// ExportRows reads the whole catalog for export, active items first.
// Returns a non-nil (possibly empty) slice — ut-docs#600 review finding F4:
// an empty catalog must marshal as `[]`, not `null`, so a dispatched
// export-type plugin can tell "declared+granted but genuinely nothing to
// export" apart from "omitted" (the same []-vs-null contract
// ExportStockRow already documents in plugin-manifest.md).
func (r *CatalogRepo) ExportRows(ctx context.Context) ([]ExportRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT i.name, COALESCE(i.sku, ''),
       COALESCE((SELECT b.barcode FROM item_barcodes b WHERE b.item_id = i.id
                 ORDER BY b.is_primary DESC, b.barcode LIMIT 1), ''),
       i.base_price, COALESCE(c.name, ''), COALESCE(i.description, ''),
       i.is_weighed,
       COALESCE((SELECT SUM(v.quantity) FROM inventory v WHERE v.item_id = i.id), 0),
       i.is_active,
       t.rate_basis_points, t.takeaway_rate_basis_points,
       i.net_quantity_value, i.net_quantity_unit, i.age_restricted, i.item_type,
       i.reorder_level, i.id
FROM items i LEFT JOIN categories c ON c.id = i.category_id
             LEFT JOIN tax_codes t ON t.id = i.tax_code_id
ORDER BY i.is_active DESC, i.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ExportRow, 0)
	var ids []string
	for rows.Next() {
		var e ExportRow
		var id string
		var rate, takeaway, nqValue sql.NullInt64
		var nqUnit sql.NullString
		if err := rows.Scan(&e.Name, &e.SKU, &e.Barcode, &e.PriceMinor, &e.Category,
			&e.Description, &e.IsWeighed, &e.Stock, &e.IsActive, &rate, &takeaway,
			&nqValue, &nqUnit, &e.AgeRestricted, &e.ItemType, &e.ReorderLevel, &id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
		if nqValue.Valid {
			n := nqValue.Int64
			e.NetQuantityValue = &n
		}
		if nqUnit.Valid {
			u := nqUnit.String
			e.NetQuantityUnit = &u
		}
		if rate.Valid {
			e.TaxRateBP, e.HasTax = int(rate.Int64), true
			if takeaway.Valid {
				e.TakeawayRateBP, e.HasTakeaway = int(takeaway.Int64), true
			}
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Tags (ut-docs#7870): one read for the whole shop, after the item
	// cursor is done. Always an array, so a consumer never meets null.
	tags, err := r.ListItemTags(ctx)
	if err != nil {
		return nil, err
	}
	for n := range out {
		out[n].Tags = tags[ids[n]]
		if out[n].Tags == nil {
			out[n].Tags = []string{}
		}
	}
	return out, nil
}

type Lookup struct {
	ID   string
	Name string
}

// CategoryNode is one row of the category table, flat — callers assemble
// the parent/child tree themselves from ParentID.
type CategoryNode struct {
	ID        string
	Name      string
	ParentID  string // empty for a top-level category
	SortOrder int
	Color     string // empty when no explicit color is set
	IsActive  bool
	// ImagePath (ut-docs#2500) is the category's image as a /public/...
	// path — an uploaded photo, the id-less generic library tile, or (on
	// rows written before ut-docs#2717, when a library pick stored its
	// path) a built-in icon — or "" for none. ImagePath and Icon may both
	// be set (ut-docs#3585): the image displays, the icon is its fallback
	// once the image is removed — iconid.Resolve/EffectiveIcon decide
	// which one a reader sees. Whether an uploaded file is actually
	// present on THIS till is the renderer's question, not the repo's.
	ImagePath string
	// Icon (manage-shop catalog contract §0.12, migration 041) is an icon
	// id "namespace:name" or "" for none. Untrusted on read: the sale
	// screen renders it only through iconid.AssetPath.
	Icon string
	// SellScreenHidden (migration 041) keeps the category and its subtree
	// off the sale screen's category strip/tabs/overflow; its items stay
	// sellable by search, scan and the All tab.
	SellScreenHidden bool
}

// ListCategories returns every category (active AND inactive, flat,
// parent_id/color intact) for building the sale-screen's nested,
// color-coded category grid — historically ListCategories fed that grid
// directly; since ut-docs#1898 the grid uses ListActiveCategories below
// instead (a deactivated category must not offer itself as a sale-screen
// tab) and this method stays only for the categories admin screen's own
// "show inactive rows too, so they can be reactivated" need — though the
// admin screen actually reads ListCategoriesForAdmin (below) for its
// per-row item counts; ListCategories itself keeps its ALL-rows contract
// and existing ordering unchanged for whatever else still relies on it.
func (r *CatalogRepo) ListCategories(ctx context.Context) ([]CategoryNode, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, name, COALESCE(parent_id, ''), sort_order, COALESCE(color, ''), is_active, COALESCE(image_path, ''),
       COALESCE(icon, ''), sell_screen_hidden
FROM categories
ORDER BY sort_order, name`)
	if err != nil {
		return nil, fmt.Errorf("list categories: %w", err)
	}
	defer rows.Close()
	var out []CategoryNode
	for rows.Next() {
		var c CategoryNode
		var active int
		if err := rows.Scan(&c.ID, &c.Name, &c.ParentID, &c.SortOrder, &c.Color, &active, &c.ImagePath, &c.Icon, &c.SellScreenHidden); err != nil {
			return nil, fmt.Errorf("list categories: %w", err)
		}
		c.IsActive = active == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListActiveCategories is ListCategories filtered to is_active = 1 — what
// every SALE-facing consumer must use instead of ListCategories
// (ut-docs#1898): the sale-screen category tab bar (ButtonStore.
// LoadCategories) and the kitchen-station routing grid
// (kitchen_stations_page.go's renderPage). The catalog item-edit category
// <select> deliberately does NOT use this — it stays on the unfiltered
// CatalogRepo.ReadLookup read (categories is in lookupUnfilteredByActive,
// see that var's own comment) precisely so a still-referenced-but-
// deactivated category never disappears from the <select> and silently
// clears an item's category_id on save (ut-docs#1898 review finding F2;
// the item-count guard on SetCategoryActive does not fully prevent this —
// see that var's comment for why).
func (r *CatalogRepo) ListActiveCategories(ctx context.Context) ([]CategoryNode, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, name, COALESCE(parent_id, ''), sort_order, COALESCE(color, ''), COALESCE(image_path, ''),
       COALESCE(icon, ''), sell_screen_hidden
FROM categories
WHERE is_active = 1
ORDER BY sort_order, name`)
	if err != nil {
		return nil, fmt.Errorf("list active categories: %w", err)
	}
	defer rows.Close()
	var out []CategoryNode
	for rows.Next() {
		var c CategoryNode
		if err := rows.Scan(&c.ID, &c.Name, &c.ParentID, &c.SortOrder, &c.Color, &c.ImagePath, &c.Icon, &c.SellScreenHidden); err != nil {
			return nil, fmt.Errorf("list active categories: %w", err)
		}
		c.IsActive = true
		out = append(out, c)
	}
	return out, rows.Err()
}

// TopLevelForFilterChips takes a ListActiveCategories result and, for
// chip-rendering purposes only, treats a category whose ParentID points at
// a category NOT present in this same active-only slice as top-level
// (ParentID cleared) — ut-docs#2140. Without this, deactivating a
// top-level category that itself holds no direct items (so
// SetCategoryActive's item-count guard doesn't block it) silently strands
// its still-active children: they keep a non-empty ParentID pointing at a
// category that no longer appears in the list, so category_filter.html's
// "only top-level nodes get a chip" rule (ut-docs#2119) never renders one
// for them, and no other chip expands to include them either. Returns a
// new slice; the input is never mutated. Safe to reuse for the CLIENT-side
// full flat list (CategoryNodesJSON) too: category-filter.js's expand()
// only ever walks a node's OWN children via their ParentID, never a node's
// own parent, so clearing an orphan's ParentID here cannot affect how its
// descendants match.
func TopLevelForFilterChips(nodes []CategoryNode) []CategoryNode {
	present := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		present[n.ID] = true
	}
	out := make([]CategoryNode, len(nodes))
	copy(out, nodes)
	for i, n := range out {
		if n.ParentID != "" && !present[n.ParentID] {
			out[i].ParentID = ""
		}
	}
	return out
}

// CategoryAdminRow is one category as the categories admin page
// (ut-docs#1898) needs it: everything ListCategories has, plus how many
// currently-ACTIVE items point at it — the count that gates deactivation
// (SetCategoryActive) and explains to the operator why a deactivate was
// blocked.
type CategoryAdminRow struct {
	ID        string
	Name      string
	ParentID  string
	SortOrder int
	Color     string
	IsActive  bool
	ItemCount int
	// VisibleItemCount (ut-docs#2541 review finding 5) is ItemCount minus
	// any item currently hidden from the sell screen (items.
	// sell_screen_hidden) — the count ButtonsHTTP.List feeds into
	// BuildCategoryGroups' pruning (a category whose active items are ALL
	// hidden has nothing to show on the sale screen and must not survive
	// pruning with an empty group). ItemCount itself is left unchanged and
	// keeps counting hidden items too: it's what the Designer's own
	// category-management list shows an admin (DesignerCategoryVM.
	// ItemCount) — an operator managing categories still needs to see that
	// a category has real items in it, hidden or not. ut-docs#2698: items
	// removed from the quick buttons (sell_screen_removed) are left out too.
	VisibleItemCount int
	ImagePath        string // ut-docs#2500, see CategoryNode.ImagePath
	Icon             string // migration 041, see CategoryNode.Icon
	SellScreenHidden bool   // migration 041, see CategoryNode.SellScreenHidden
	// UpdatedAt is the category's updated_at as read (ut-docs#3606): the
	// /categories dialog and the Designer's form send it back as the
	// write-through's base_updated_at.
	UpdatedAt string
}

// ListCategoriesForAdmin returns every category (active and inactive, so a
// retired one can be reactivated) with its active-item count in one query —
// a LEFT JOIN + COUNT, the same idiom BarcodeExists/SKUExists in this file
// already use for a cheap aggregate, avoiding an N+1 per-row count query.
func (r *CatalogRepo) ListCategoriesForAdmin(ctx context.Context) ([]CategoryAdminRow, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT c.id, c.name, COALESCE(c.parent_id, ''), c.sort_order, COALESCE(c.color, ''), c.is_active,
       COUNT(i.id) AS item_count,
       COUNT(CASE WHEN i.sell_screen_hidden = 0 AND i.sell_screen_removed = 0 THEN i.id END) AS visible_item_count,
       COALESCE(c.image_path, ''), COALESCE(c.icon, ''), c.sell_screen_hidden,
       COALESCE(c.updated_at, '')
FROM categories c
LEFT JOIN items i ON i.category_id = c.id AND i.is_active = 1
GROUP BY c.id
ORDER BY c.sort_order, c.name`)
	if err != nil {
		return nil, fmt.Errorf("list categories for admin: %w", err)
	}
	defer rows.Close()
	out := make([]CategoryAdminRow, 0)
	for rows.Next() {
		var c CategoryAdminRow
		var active int
		if err := rows.Scan(&c.ID, &c.Name, &c.ParentID, &c.SortOrder, &c.Color, &active, &c.ItemCount, &c.VisibleItemCount, &c.ImagePath, &c.Icon, &c.SellScreenHidden, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("list categories for admin: %w", err)
		}
		c.IsActive = active == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrCategoryNameRequired reports that CreateCategory/RenameCategory got a
// blank (post-trim) name — the categories admin page (ut-docs#1898) maps
// this to a localized validation message instead of writing an empty row.
var ErrCategoryNameRequired = errors.New("category name is required")

// ErrCategoryNotFound reports that RenameCategory/SetCategoryActive's id
// doesn't match any categories row.
var ErrCategoryNotFound = errors.New("category not found")

// ErrCategoryHasItems reports that SetCategoryActive(..., false) was
// refused because Count active items still point at the category — the
// AC's "deactivating a category with items in it is handled explicitly
// (blocked, not a silent fall-back-to-uncategorised or cascade)"
// requirement (ut-docs#1898). No row is changed when this is returned.
type ErrCategoryHasItems struct{ Count int }

func (e *ErrCategoryHasItems) Error() string {
	return fmt.Sprintf("category has %d active item(s)", e.Count)
}

// CreateCategory adds a new, active, top-level category (ut-docs#1898).
// Nesting is out of scope for the admin screen — parent_id is always NULL
// here, matching this card's non-goals; EnsureCategory (import) and any
// pre-existing nested data are unaffected. sort_order appends to the end of
// the existing list (current max + 1, or 0 for the first category) so a
// newly-created category shows up last, not interleaved.
func (r *CatalogRepo) CreateCategory(ctx context.Context, name string) (string, error) {
	return r.CreateCategoryWithColor(ctx, name, "")
}

// CreateCategoryWithColor is CreateCategory plus the category's tile/tab
// colour (ut-docs#2284) — one of catalogtypes.ItemColors()' hex values, or
// "" for none, stored as NULL. Validation against the palette is the
// caller's job (categories_page.go, same as the item editor's
// validateLookups): the repo stays a plain persistence layer.
func (r *CatalogRepo) CreateCategoryWithColor(ctx context.Context, name, color string) (string, error) {
	return r.CreateCategoryWithColorHidden(ctx, name, color, false)
}

// CreateCategoryWithColorHidden is CreateCategoryWithColor plus the
// category's sell_screen_hidden flag (the editor's "Show on the sale
// screen" box, manage-shop catalog contract §3.2), written by the SAME
// INSERT so a failure can't leave a half-saved category behind.
//
// The name is refused with ErrNameInvalidCharacters when it holds control or
// invisible characters (ut-docs#5858). CreateCategoryWithColor, shared with
// my. directives, checks too (ut-docs#5871): a create has no stored name to
// tolerate.
func (r *CatalogRepo) CreateCategoryWithColorHidden(ctx context.Context, name, color string, hidden bool) (string, error) {
	name, err := CheckSingleLineName(name)
	if err != nil {
		return "", err
	}
	return r.createCategoryRow(ctx, name, color, hidden)
}

func (r *CatalogRepo) createCategoryRow(ctx context.Context, name, color string, hidden bool) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ErrCategoryNameRequired
	}
	var maxOrder sql.NullInt64
	if err := r.db.QueryRowContext(ctx, `SELECT MAX(sort_order) FROM categories`).Scan(&maxOrder); err != nil {
		return "", fmt.Errorf("create category: %w", err)
	}
	sortOrder := 0
	if maxOrder.Valid {
		sortOrder = int(maxOrder.Int64) + 1
	}
	id := uuid.NewString()
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO categories (id, name, sort_order, is_active, color, sell_screen_hidden) VALUES (?, ?, ?, 1, ?, ?)`,
		id, name, sortOrder, nullableString(strings.TrimSpace(color)), boolToInt(hidden)); err != nil {
		return "", fmt.Errorf("create category: %w", err)
	}
	return id, nil
}

// RenameCategory changes a category's display name; id (and every item
// pointing at it) is unaffected.
func (r *CatalogRepo) RenameCategory(ctx context.Context, id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrCategoryNameRequired
	}
	res, err := r.db.ExecContext(ctx, `UPDATE categories SET name = ?, updated_at = datetime('now') WHERE id = ?`, name, id)
	if err != nil {
		return fmt.Errorf("rename category: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCategoryNotFound
	}
	return nil
}

// UpdateCategory writes a category's name AND colour in one statement —
// the category editor's Save (ut-docs#2284) submits both together, so a
// two-call rename-then-recolour could half-apply. Same contract as
// RenameCategory otherwise: blank name → ErrCategoryNameRequired, unknown
// id → ErrCategoryNotFound, nothing else on the row (sort order, active
// flag, parent) is touched. An empty colour clears the column (NULL,
// read back as "") — how the picker's "No colour" tile is stored.
//
// The name is checked with the single-line rule unless it equals the stored
// one (ut-docs#5871: a category stored before the rule stays editable).
func (r *CatalogRepo) UpdateCategory(ctx context.Context, id, name, color string) error {
	if strings.TrimSpace(name) == "" {
		return ErrCategoryNameRequired
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("update category: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var stored string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM categories WHERE id = ?`, id).Scan(&stored); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCategoryNotFound
		}
		return fmt.Errorf("update category: load: %w", err)
	}
	n, err := checkReceivedName(&stored, name)
	if err != nil {
		return err
	}
	if err := updateCategoryRowExec(ctx, tx, id, n, color, nil); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("update category: commit: %w", err)
	}
	return nil
}

// UpdateCategoryWithHidden is UpdateCategory plus, when hidden is non-nil,
// the sell_screen_hidden flag — in the SAME UPDATE statement, so the
// editor's Save can't rename a category and then fail on the flag (review
// finding 6). nil leaves the flag as it is.
//
// Admin-screen entry point: always refuses control/invisible characters in
// name (ErrNameInvalidCharacters, ut-docs#5858), even an unchanged stored
// one; UpdateCategory (directives) tolerates an unchanged stored name
// (ut-docs#5871).
func (r *CatalogRepo) UpdateCategoryWithHidden(ctx context.Context, id, name, color string, hidden *bool) error {
	name, err := CheckSingleLineName(name)
	if err != nil {
		return err
	}
	return updateCategoryRowExec(ctx, r.db, id, name, color, hidden)
}

func updateCategoryRowExec(ctx context.Context, q dbExecutor, id, name, color string, hidden *bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrCategoryNameRequired
	}
	var hiddenArg any
	if hidden != nil {
		hiddenArg = boolToInt(*hidden)
	}
	res, err := q.ExecContext(ctx, `UPDATE categories SET name = ?, color = ?, sell_screen_hidden = COALESCE(?, sell_screen_hidden), updated_at = datetime('now') WHERE id = ?`,
		name, nullableString(strings.TrimSpace(color)), hiddenArg, id)
	if err != nil {
		return fmt.Errorf("update category: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCategoryNotFound
	}
	return nil
}

// SetCategoryPicture writes a category's two picture columns in one UPDATE
// (ut-docs#2500, #2717, #3585): the image path (an uploaded photo's
// /public/assets/categories/<id>/thumb.png, or the id-less generic library
// tile) and the icon id ("lucide:beer", contract §0.12). Both may be set at
// once — a category can keep an icon underneath its photo — and each ""
// stores NULL in that column, so a caller that wants to keep one column
// passes its current value (see CategoryPicture). Which one is displayed
// (the image wins, else the icon) is decided by the iconid package
// (iconid.Resolve / EffectiveIcon), not here. A malformed icon id is
// refused; an unknown category is ErrCategoryNotFound. Validating the path
// (a written upload, a library key) is the handler's job.
func (r *CatalogRepo) SetCategoryPicture(ctx context.Context, id, imagePath, icon string) error {
	imagePath, icon = strings.TrimSpace(imagePath), strings.TrimSpace(icon)
	if icon != "" && !iconid.ValidFormat(icon) {
		return fmt.Errorf("icon %q is not a valid icon id", icon)
	}
	res, err := r.db.ExecContext(ctx, `UPDATE categories SET image_path = ?, icon = ?, updated_at = datetime('now') WHERE id = ?`,
		nullableString(imagePath), nullableString(icon), id)
	if err != nil {
		return fmt.Errorf("set category picture: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCategoryNotFound
	}
	return nil
}

// CategoryPictureRow is a category's name, its image path (an uploaded
// photo, or a library tile an older till stored as a path) and its icon id
// — both may be set at once (ut-docs#3585); iconid.Resolve decides which
// one displays.
type CategoryPictureRow struct {
	Name      string
	ImagePath string
	Icon      string
}

// CategoryPicture reads a category's picture, active or not (ok=false: no
// such row). The set_catalog_image directive (ut-docs#3139) checks the
// category is on this till and what it currently shows with it.
func (r *CatalogRepo) CategoryPicture(ctx context.Context, id string) (CategoryPictureRow, bool, error) {
	var c CategoryPictureRow
	err := r.db.QueryRowContext(ctx, `SELECT name, COALESCE(image_path, ''), COALESCE(icon, '') FROM categories WHERE id = ?`, id).
		Scan(&c.Name, &c.ImagePath, &c.Icon)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("category picture: %w", err)
	}
	c.Name = stripRetireMangle(id, c.Name)
	return c, true, nil
}

// ErrModifierGroupNotFound / ErrKitchenStationNotFound: UpdateCategoryPartial
// was handed a link to a group or station this till doesn't have.
var (
	ErrModifierGroupNotFound  = errors.New("modifier group not found")
	ErrKitchenStationNotFound = errors.New("kitchen station not found")
)

// CategoryPatchResult is what UpdateCategoryPartial actually left in place:
// the category's name and, for each link set the patch touched, the
// effective ids written (nil when that set was left alone) — inactive links
// the repo kept included, so an audit row records the real outcome.
type CategoryPatchResult struct {
	Name       string
	GroupIDs   []string
	StationIDs []string
}

// CategoryPatch is a partial category edit: a nil field is left untouched,
// a non-nil one is set. Color "" clears the colour; an empty (non-nil) id
// list clears that link set. The id lists replace the whole set, in order.
type CategoryPatch struct {
	Name       *string
	Color      *string
	GroupIDs   *[]string
	StationIDs *[]string
}

// UpdateCategoryPartial applies a CategoryPatch to an existing category —
// the row and both link sets (category_modifier_group_links,
// category_station_routes) — in one transaction, and returns what it left in
// place (ut-docs#2354, the cloud's update_category directive). The tx is
// BEGIN IMMEDIATE via the DSN (_txlock=immediate), so the read-modify-write
// of name/colour can't lose a concurrent local edit, as in UpdateItemPartial.
// Everything is validated before anything is written: a missing category,
// a blank name, any unknown station id, or a group id that is unknown or
// inactive refuses the whole edit — the local dialog only offers active
// groups and refuses a tampered inactive one (categories_page.go), and so
// does this path.
// Blank and repeated ids are dropped. Links to groups that are inactive and
// not in the submitted list are kept, the same rule the local dialog's
// saveCategoryLinks applies (ut-docs#2284): a picker of active groups can't
// express them, so a replace-all must not silently drop them. Colour
// palette validation is the caller's (catalogtypes.ValidItemColor).
func (r *CatalogRepo) UpdateCategoryPartial(ctx context.Context, id string, p CategoryPatch) (CategoryPatchResult, error) {
	var res CategoryPatchResult
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("update category partial: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var name, color string
	if err := tx.QueryRowContext(ctx,
		`SELECT name, COALESCE(color, '') FROM categories WHERE id = ?`, id).Scan(&name, &color); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return res, ErrCategoryNotFound
		}
		return res, fmt.Errorf("update category partial: load: %w", err)
	}
	if p.Name != nil {
		storedName := name
		name = strings.TrimSpace(*p.Name)
		if name == "" {
			return res, ErrCategoryNameRequired
		}
		var err error
		if name, err = checkReceivedName(&storedName, name); err != nil {
			return res, err
		}
	}
	if p.Color != nil {
		color = strings.TrimSpace(*p.Color)
	}

	if _, err := tx.ExecContext(ctx, `UPDATE categories SET name = ?, color = ?, updated_at = datetime('now') WHERE id = ?`,
		name, nullableString(color), id); err != nil {
		return res, fmt.Errorf("update category partial: row: %w", err)
	}
	groupIDs, stationIDs, err := writeCategoryLinksTx(ctx, tx, id, p.GroupIDs, p.StationIDs)
	if err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("update category partial: commit: %w", err)
	}
	res.Name = name
	if p.GroupIDs != nil {
		res.GroupIDs = append([]string{}, groupIDs...)
	}
	if p.StationIDs != nil {
		res.StationIDs = append([]string{}, stationIDs...)
	}
	return res, nil
}

// writeCategoryLinksTx replaces a category's modifier-group links and/or
// kitchen-station routes inside the caller's transaction — the shared link
// half of UpdateCategoryPartial (update_category) and SaveCategory
// (save_category). A nil list leaves that set untouched. Every id is
// validated before anything is written: an unknown station id, or a group
// id that is unknown or inactive, refuses the whole edit (the local dialog
// only offers active groups). Blank and repeated ids are dropped. Links to
// inactive groups that are not in the submitted list are kept (the
// ut-docs#2284 rule: a picker of active groups can't express them). Returns
// the effective ids written for each set it touched (nil otherwise).
func writeCategoryLinksTx(ctx context.Context, tx *sql.Tx, id string, groups, stations *[]string) (groupIDs, stationIDs []string, err error) {
	if groups != nil {
		groupIDs = dedupeIDs(*groups)
		for _, gid := range groupIDs {
			if ok, err := rowExists(ctx, tx, `SELECT 1 FROM item_modifier_groups WHERE id = ? AND is_active = 1`, gid); err != nil {
				return nil, nil, fmt.Errorf("category links: check group: %w", err)
			} else if !ok {
				return nil, nil, fmt.Errorf("%w: %s", ErrModifierGroupNotFound, gid)
			}
		}
		submitted := make(map[string]bool, len(groupIDs))
		for _, gid := range groupIDs {
			submitted[gid] = true
		}
		rows, err := tx.QueryContext(ctx, `
SELECT l.group_id FROM category_modifier_group_links l
JOIN item_modifier_groups g ON g.id = l.group_id
WHERE l.category_id = ? AND g.is_active = 0
ORDER BY l.sort_order, g.name`, id)
		if err != nil {
			return nil, nil, fmt.Errorf("category links: inactive links: %w", err)
		}
		var keep []string
		for rows.Next() {
			var gid string
			if err := rows.Scan(&gid); err != nil {
				rows.Close()
				return nil, nil, fmt.Errorf("category links: inactive links: %w", err)
			}
			if !submitted[gid] {
				keep = append(keep, gid)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, fmt.Errorf("category links: inactive links: %w", err)
		}
		groupIDs = append(groupIDs, keep...)
	}
	if stations != nil {
		stationIDs = dedupeIDs(*stations)
		for _, sid := range stationIDs {
			if ok, err := rowExists(ctx, tx, `SELECT 1 FROM kitchen_stations WHERE id = ?`, sid); err != nil {
				return nil, nil, fmt.Errorf("category links: check station: %w", err)
			} else if !ok {
				return nil, nil, fmt.Errorf("%w: %s", ErrKitchenStationNotFound, sid)
			}
		}
	}
	if groups != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM category_modifier_group_links WHERE category_id = ?`, id); err != nil {
			return nil, nil, fmt.Errorf("category links: clear groups: %w", err)
		}
		for i, gid := range groupIDs {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO category_modifier_group_links (category_id, group_id, sort_order) VALUES (?, ?, ?)`,
				id, gid, i); err != nil {
				return nil, nil, fmt.Errorf("category links: link group: %w", err)
			}
		}
	}
	if stations != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM category_station_routes WHERE category_id = ?`, id); err != nil {
			return nil, nil, fmt.Errorf("category links: clear stations: %w", err)
		}
		for _, sid := range stationIDs {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO category_station_routes (category_id, station_id) VALUES (?, ?)`, id, sid); err != nil {
				return nil, nil, fmt.Errorf("category links: route station: %w", err)
			}
		}
	}
	return groupIDs, stationIDs, nil
}

// dedupeIDs trims ids and drops blanks and repeats, keeping first-seen order.
func dedupeIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, s := range ids {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// rowExists reports whether query (a SELECT 1 … WHERE id = ?) finds a row.
func rowExists(ctx context.Context, tx *sql.Tx, query, arg string) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx, query, arg).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// activeItemCountForCategory counts currently-active items pointing at
// categoryID — shared by SetCategoryActive's deactivate guard.
func activeItemCountForCategory(ctx context.Context, ex execer, categoryID string) (int, error) {
	var n int
	if err := ex.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM items WHERE category_id = ? AND is_active = 1`, categoryID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count active items for category: %w", err)
	}
	return n, nil
}

// SetCategoryActive soft-disables/re-enables a category (ut-docs#1898,
// mirrors SetStockLocationActive's pattern). Deactivating is refused
// (ErrCategoryHasItems, no row changed) while any active item still points
// at it — deactivate/delete-with-items is handled explicitly rather than
// silently reassigning those items to "uncategorised" or cascading the
// deactivation onto them. Reactivating never needs this guard.
func (r *CatalogRepo) SetCategoryActive(ctx context.Context, id string, active bool) error {
	return setCategoryActiveExec(ctx, r.db, id, active)
}

// SetCategoryActiveTx is SetCategoryActive inside the caller's transaction
// (the cloud catalogue pull, ADR-0162 §4, ut-docs#4463) — the same
// has-active-items refusal.
func (r *CatalogRepo) SetCategoryActiveTx(ctx context.Context, tx *sql.Tx, id string, active bool) error {
	return setCategoryActiveExec(ctx, tx, id, active)
}

func setCategoryActiveExec(ctx context.Context, ex execer, id string, active bool) error {
	if !active {
		n, err := activeItemCountForCategory(ctx, ex, id)
		if err != nil {
			return err
		}
		if n > 0 {
			return &ErrCategoryHasItems{Count: n}
		}
	}
	v := 0
	if active {
		v = 1
	}
	res, err := ex.ExecContext(ctx, `UPDATE categories SET is_active = ?, updated_at = datetime('now') WHERE id = ?`, v, id)
	if err != nil {
		return fmt.Errorf("set category active: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCategoryNotFound
	}
	return nil
}

// SetCategorySortOrder persists a full reorder — one UPDATE per position,
// in a transaction — mirroring ShortcutsRepo.UpdateOrder's shape
// (internal/data/shortcuts_repo.go), the repo-side counterpart of
// buttons_api.go's move-up/move-down reorder endpoint this card's own
// reorder route is modelled on.
//
// A category orderedIDs leaves out still gets a slot, appended after the
// posted ones in its own existing relative order, instead of keeping its
// old sort_order — which could otherwise tie with a renumbered posted id
// (ut-docs#2482). Both local callers (designer_categories_api.go's and
// categories_page.go's reorder routes) already send every category, active
// and inactive. The set_category_order cloud directive (ut-docs#3075) may
// not: a category created on the till after the owner loaded my. is left
// out, and lands here after the listed ones.
func (r *CatalogRepo) SetCategorySortOrder(ctx context.Context, orderedIDs []string) error {
	return r.setCategorySortOrder(ctx, orderedIDs, false)
}

// SetCategorySortOrderKnown is SetCategorySortOrder for the set_category_order
// cloud directive (ut-docs#3075, manage-shop contract §3.8): an id with no
// categories row (active or inactive) refuses the whole list with
// ErrCategoryNotFound naming the first such id, and nothing is written. The
// check reads the same rows inside the same write transaction (the DSN's
// _txlock=immediate makes it BEGIN IMMEDIATE), so no concurrent write can
// slip between the check and the UPDATEs.
func (r *CatalogRepo) SetCategorySortOrderKnown(ctx context.Context, orderedIDs []string) error {
	return r.setCategorySortOrder(ctx, orderedIDs, true)
}

func (r *CatalogRepo) setCategorySortOrder(ctx context.Context, orderedIDs []string, knownOnly bool) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set category sort order: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id FROM categories ORDER BY sort_order, name`)
	if err != nil {
		return fmt.Errorf("set category sort order: %w", err)
	}
	posted := make(map[string]bool, len(orderedIDs))
	for _, id := range orderedIDs {
		posted[id] = true
	}
	var missing []string
	present := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("set category sort order: %w", err)
		}
		present[id] = true
		if !posted[id] {
			missing = append(missing, id)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("set category sort order: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("set category sort order: %w", err)
	}
	if knownOnly {
		for _, id := range orderedIDs {
			if !present[id] {
				return fmt.Errorf("%w: %s", ErrCategoryNotFound, id)
			}
		}
	}
	full := append(append(make([]string, 0, len(orderedIDs)+len(missing)), orderedIDs...), missing...)

	stmt, err := tx.PrepareContext(ctx, `UPDATE categories SET sort_order = ?, updated_at = datetime('now') WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("set category sort order: %w", err)
	}
	defer stmt.Close()
	for i, id := range full {
		if _, err := stmt.ExecContext(ctx, i, id); err != nil {
			return fmt.Errorf("set category sort order: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set category sort order: %w", err)
	}
	return nil
}

// lookupUnfilteredByActive names the lookup tables ReadLookup returns in
// full regardless of is_active. brands (ut-docs#1610): migration 004 added
// the column so a retired brand is flagged like the other five UNIQUE-
// display tables, but /catalog feeds its item-edit brand <select> from this
// reader — so a retired-but-still-referenced brand must keep appearing
// under its real name exactly as it did before the column existed. Hiding
// it would let the next save of that item silently clear its brand_id (the
// <select> can no longer offer the value), the same failure ListAllTaxCodes
// exists to prevent for the tax-code <select>. (Prior to ut-docs#1951 this
// also fed the catalog list's own brand-name display; that display is gone
// with the table, but the <select>'s own need for the full set is
// unchanged.)
//
// categories (ut-docs#1898 review finding F2): same failure, two writers
// this time — SetCategoryActive's own item-count guard keeps a *manually*
// deactivated category free of active items at the moment it flips, but
// admin-sync's FK-blocked retire-in-place (sync_admin_repo.go
// deleteMissing, enabled for categories by this same card) bypasses that
// guard entirely, and a manually-deactivated category can still end up
// referenced later if one of its (inactive-at-the-time) items is
// reactivated. Either way, filtering ReadLookup("categories") would blank
// catalog.html's item-edit <select> for a still-referenced category and
// silently null its category_id on the next save — unlike brands/tax
// codes, categories has no "(inactive)" label on this <select> today
// (tracked as a follow-up, not required to fix the data-loss risk): the
// name simply keeps appearing, matching pre-#1898 behaviour exactly.
// ListActiveCategories (below) remains the correct, filtered read for
// every SALE-facing surface (sale-screen tabs, kitchen-station routing) —
// only this item-edit/row-resolver path needs the unfiltered read.
var lookupUnfilteredByActive = map[string]bool{"brands": true, "categories": true}

func (r *CatalogRepo) ReadLookup(ctx context.Context, table string) ([]Lookup, error) {
	var rows *sql.Rows
	var err error
	if lookupUnfilteredByActive[table] {
		rows, err = r.db.QueryContext(ctx, `SELECT id, name FROM `+table+` ORDER BY name`)
	} else {
		rows, err = r.db.QueryContext(ctx, `SELECT id, name FROM `+table+` WHERE (is_active IS NULL OR is_active = 1) ORDER BY name`)
		if err != nil && strings.Contains(err.Error(), "no such column: is_active") {
			rows, err = r.db.QueryContext(ctx, `SELECT id, name FROM `+table+` ORDER BY name`)
		}
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var res []Lookup
	for rows.Next() {
		var l Lookup
		if err := rows.Scan(&l.ID, &l.Name); err != nil {
			return nil, err
		}
		l.Name = stripRetireMangle(l.ID, l.Name)
		res = append(res, l)
	}
	return res, rows.Err()
}

// ErrLookupNotFound reports that GetLookup's id doesn't exist in the given
// lookup table (ut-docs#1430).
var ErrLookupNotFound = errors.New("lookup not found")

// GetLookup looks up a single row (category/brand/etc.) by id, wrapping
// sql.ErrNoRows as ErrLookupNotFound. Single-row equivalent of ReadLookup,
// for call sites (a per-mutation row re-render) that need just one name and
// would otherwise pay a whole-table read for it -- same rationale as
// GetTaxCode/ErrTaxCodeNotFound alongside ListAllTaxCodes (ut-docs#1430,
// mirroring ut-docs#1363's row_oob.go single-row taxCodeName resolution).
func (r *CatalogRepo) GetLookup(ctx context.Context, table string, id string) (Lookup, error) {
	var l Lookup
	err := r.db.QueryRowContext(ctx, `SELECT id, name FROM `+table+` WHERE id = ?`, id).Scan(&l.ID, &l.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return Lookup{}, ErrLookupNotFound
	}
	if err != nil {
		return Lookup{}, err
	}
	l.Name = stripRetireMangle(l.ID, l.Name)
	return l, nil
}

// ValidateLookup checks existence of ids in a lookup table.
func (r *CatalogRepo) ValidateLookup(ctx context.Context, table string, id string, required bool) error {
	if id == "" && !required {
		return nil
	}
	var exists int
	if err := r.db.QueryRowContext(ctx, `SELECT 1 FROM `+table+` WHERE id = ?`, id).Scan(&exists); err != nil {
		return errors.New("invalid " + table + " id")
	}
	return nil
}

func (r *CatalogRepo) DeactivateItem(ctx context.Context, itemID string) error {
	if itemID == "" {
		return errors.New("itemID required")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("deactivate item: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deactivateItemTx(ctx, tx, itemID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("deactivate item: commit: %w", err)
	}
	return nil
}

// DeactivateItemTx is DeactivateItem inside the caller's transaction (the
// cloud catalogue pull's tombstone rule for an item that cannot be deleted,
// ADR-0162 §4, ut-docs#4463). An unknown or already inactive item is
// ErrItemNotFound, as DeactivateItem.
func (r *CatalogRepo) DeactivateItemTx(ctx context.Context, tx *sql.Tx, itemID string) error {
	if itemID == "" {
		return errors.New("itemID required")
	}
	return deactivateItemTx(ctx, tx, itemID)
}

func deactivateItemTx(ctx context.Context, tx *sql.Tx, itemID string) error {
	// ut-docs#2541 review finding 4: AND is_active = 1 plus a RowsAffected
	// check -- an unknown id or one that's already inactive must refuse
	// with ErrItemNotFound, not silently no-op (its own doc comment has the
	// full rationale; this is the jiggle-mode trash badge's own repo call).
	// The item and its variants' cascade commit together (ut-docs#4348): a
	// half-applied switch-off would leave variants live under a dead item,
	// or retired without the flag that brings them back.
	res, err := tx.ExecContext(ctx, `UPDATE items SET is_active = 0, updated_at = datetime('now') WHERE id = ? AND is_active = 1`, itemID)
	if err != nil {
		return fmt.Errorf("deactivate item: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("deactivate item: %w", err)
	} else if n == 0 {
		return ErrItemNotFound
	}
	if err := cascadeItemActiveToVariants(ctx, tx, itemID, true, false); err != nil {
		return fmt.Errorf("deactivate item: %w", err)
	}
	return nil
}

// cascadeItemActiveToVariants carries an item's on/off switch to its
// variants (ut-docs#4348), inside the caller's transaction. Every item
// writer that changes items.is_active calls it with the item's state
// before and after the write; it does nothing unless the state changed.
//
//   - on -> off retires every live variant and marks it
//     retired_with_item = 1. A variant already off keeps 0: that is how
//     "switched off on its own" is remembered.
//   - off -> on revives exactly the variants marked retired_with_item = 1
//     and clears the flag; one switched off on its own stays off.
//
// Explicit per-variant on/off writes clear the flag (DeactivateVariant,
// SaveVariant, UpdateVariant), so it only ever means "off because its
// item was switched off".
func cascadeItemActiveToVariants(ctx context.Context, ex execer, itemID string, wasActive, nowActive bool) error {
	switch {
	case wasActive && !nowActive:
		if _, err := ex.ExecContext(ctx, `UPDATE item_variants SET is_active = 0, retired_with_item = 1, updated_at = datetime('now') WHERE item_id = ? AND is_active = 1`, itemID); err != nil {
			return fmt.Errorf("retire variants with item: %w", err)
		}
	case !wasActive && nowActive:
		if _, err := ex.ExecContext(ctx, `UPDATE item_variants SET is_active = 1, retired_with_item = 0, updated_at = datetime('now') WHERE item_id = ? AND is_active = 0 AND retired_with_item = 1`, itemID); err != nil {
			return fmt.Errorf("revive variants with item: %w", err)
		}
	}
	return nil
}

// ErrItemNotFound reports that SetSellScreenHidden/DeactivateItem's itemID
// matches no ACTIVE item (ut-docs#2541 review finding 4) -- an unknown id,
// or one whose item is already inactive/deleted. Before this, both methods
// silently no-opped (their UPDATE touched zero rows, no error), so the
// hide/unhide/delete-item routes answered 200 and wrote an audit row for an
// action that never actually did anything.
var ErrItemNotFound = errors.New("item not found")

// HiddenItem is one row of ListSellScreenHidden — the Designer's "Hidden
// from sell screen" section (ut-docs#2541).
type HiddenItem struct {
	ItemID string
	Name   string
}

// SetSellScreenHidden sets or clears items.sell_screen_hidden for itemID
// (ut-docs#2541) — hiding an item takes it off the sell-screen quick-button
// grid and the All grid at rest, while barcode scan and live search stay
// unfiltered (SearchSellable, the scan resolver) so a hidden item still
// rings up.
//
// ut-docs#2698: hiding no longer deletes the item's explicit
// shortcut_buttons row. The row is what keeps the tile's POSITION: while the
// grid is being edited (sale-screen jiggle mode, the Designer) a hidden tile
// is shown greyed in the same spot with an Unhide badge, and unhiding puts it
// back there. The rest view filters the row out at read time
// (ShortcutsRepo.LoadButtons). Taking an item off the quick buttons for good
// is RemoveFromSellScreen.
func (r *CatalogRepo) SetSellScreenHidden(ctx context.Context, itemID string, hidden bool) error {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return errors.New("itemID required")
	}
	v := 0
	if hidden {
		v = 1
	}
	// ut-docs#2541 review finding 4: AND is_active = 1 -- an unknown id or
	// an already-inactive item's id must refuse, not silently no-op (see
	// ErrItemNotFound's own doc comment).
	res, err := r.db.ExecContext(ctx, `UPDATE items SET sell_screen_hidden = ?, updated_at = datetime('now') WHERE id = ? AND is_active = 1`, v, itemID)
	if err != nil {
		return fmt.Errorf("set sell screen hidden: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("set sell screen hidden: %w", err)
	} else if n == 0 {
		return ErrItemNotFound
	}
	return nil
}

// RemoveFromSellScreen takes itemID off the sell-screen quick buttons for
// good (ut-docs#2698, the trash badge): sets items.sell_screen_removed,
// clears sell_screen_hidden (removed wins — the item must not linger in the
// Designer's "Hidden from sell screen" list, whose Unhide could not bring it
// back) and deletes any explicit shortcut_buttons row, in one transaction so
// a failure can never leave the flag without the row cleared or vice versa.
// The catalog item itself stays ACTIVE: it keeps selling by scan and search,
// and ButtonStore.Add (from search) makes it a quick button again. Unknown or
// inactive ids refuse with ErrItemNotFound, like SetSellScreenHidden.
func (r *CatalogRepo) RemoveFromSellScreen(ctx context.Context, itemID string) error {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return errors.New("itemID required")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("remove from sell screen: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE items SET sell_screen_removed = 1, sell_screen_hidden = 0, updated_at = datetime('now') WHERE id = ? AND is_active = 1`, itemID)
	if err != nil {
		return fmt.Errorf("remove from sell screen: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("remove from sell screen: %w", err)
	} else if n == 0 {
		return ErrItemNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM shortcut_buttons WHERE item_id = ?`, itemID); err != nil {
		return fmt.Errorf("remove from sell screen: clear shortcut rows: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("remove from sell screen: %w", err)
	}
	return nil
}

// SetItemCategory moves itemID into categoryID (ut-docs#2465): the sale
// screen's / Designer's jiggle-mode "move this quick button to another
// category" -- a drag onto a category tab, or the Move to category badge's
// dialog, via POST /api/buttons/recategorize. A blank categoryID clears the
// category (NULL, the Uncategorised bucket). An unknown or inactive category
// refuses with ErrCategoryNotFound; an unknown or inactive item with
// ErrItemNotFound -- never a silent zero-row no-op (ut-docs#2541 finding 4).
//
// Only category_id (and updated_at, like every other single-column setter
// here) changes. Everything else the catalog editor's full-row update
// (updateItemExec) sets off for a category change comes from the items
// table's own triggers, so this path gets it too without a second copy: the
// admin-sync version (migration 023, what a replica's pull and the fleet
// nudge key off) and the sell-screen generation (migration 047, the #2501
// render cache and sell-screen-watch.js's live refresh). The editor writes
// no audit row and no outbox entry for a category change either; the
// elevated-PIN audit lives in the route, like its siblings'.
//
// The check and the write share one transaction (BEGIN IMMEDIATE via the
// DSN, ut-docs#311), so a category deactivated in between can't be the one
// written.
func (r *CatalogRepo) SetItemCategory(ctx context.Context, itemID, categoryID string) error {
	itemID = strings.TrimSpace(itemID)
	categoryID = strings.TrimSpace(categoryID)
	if itemID == "" {
		return ErrItemNotFound
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set item category: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if categoryID != "" {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM categories WHERE id = ? AND is_active = 1`, categoryID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCategoryNotFound
		}
		if err != nil {
			return fmt.Errorf("set item category: %w", err)
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE items SET category_id = ?, updated_at = datetime('now') WHERE id = ? AND is_active = 1`, nullableString(categoryID), itemID)
	if err != nil {
		return fmt.Errorf("set item category: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("set item category: %w", err)
	} else if n == 0 {
		return ErrItemNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set item category: %w", err)
	}
	return nil
}

// UnhideAllSellScreen clears items.sell_screen_hidden for every ACTIVE
// hidden item in one statement (ut-docs#2614 — the Designer's "Show all N
// on the sell screen") and returns how many items it unhid (0 when none
// were hidden, not an error). Inactive items are left alone, matching
// ListSellScreenHidden's own is_active filter, and so is a removed item
// (ut-docs#2698: sell_screen_removed wins, and it isn't listed either — the
// count here must match the list's). No shortcut_buttons rows are written:
// an unhidden item returns to its kept row's position, or as an implicit
// tile (ut-docs#2541).
func (r *CatalogRepo) UnhideAllSellScreen(ctx context.Context) (int, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE items SET sell_screen_hidden = 0, updated_at = datetime('now') WHERE sell_screen_hidden = 1 AND sell_screen_removed = 0 AND is_active = 1`)
	if err != nil {
		return 0, fmt.Errorf("unhide all sell screen: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("unhide all sell screen: %w", err)
	}
	return int(n), nil
}

// ListSellScreenHidden returns every ACTIVE item currently hidden from the
// sell screen (ut-docs#2541) — a deactivated item is never listed here even
// if it was hidden before deactivation: the Designer's "Hidden from sell
// screen" section is about items an operator could otherwise see and add
// back, not the catalog's own inactive/deleted items (those are the
// catalog page's concern). A removed item (ut-docs#2698) is not listed
// either: Unhide can't bring it back, only adding it from search can.
func (r *CatalogRepo) ListSellScreenHidden(ctx context.Context) ([]HiddenItem, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, name FROM items WHERE is_active = 1 AND sell_screen_hidden = 1 AND sell_screen_removed = 0 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HiddenItem
	for rows.Next() {
		var h HiddenItem
		if err := rows.Scan(&h.ItemID, &h.Name); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SellScreenStates returns the item ids currently hidden from the sell
// screen and those removed from its quick buttons (ut-docs#2541/#2698), in
// ONE query — what ButtonStore's grid loads and the sell-screen search need
// to mark (hidden → greyed in edit mode) or drop (removed) a tile. An item
// carrying both flags is reported as removed only (removed wins). No
// is_active filter: callers intersect this against an already-active item
// list, so an inactive item's flags are simply never looked up.
func (r *CatalogRepo) SellScreenStates(ctx context.Context) (hidden, removed map[string]bool, err error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, sell_screen_hidden, sell_screen_removed FROM items WHERE sell_screen_hidden = 1 OR sell_screen_removed = 1`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	hidden, removed = map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var id string
		var h, rm int
		if err := rows.Scan(&id, &h, &rm); err != nil {
			return nil, nil, err
		}
		if rm == 1 {
			removed[id] = true
		} else if h == 1 {
			hidden[id] = true
		}
	}
	return hidden, removed, rows.Err()
}

func (r *CatalogRepo) DeactivateVariant(ctx context.Context, variantID string) error {
	if variantID == "" {
		return errors.New("variantID required")
	}
	// An explicit switch-off: the variant stays off when its item is next
	// switched back on, so retired_with_item clears (ut-docs#4348).
	if _, err := r.db.ExecContext(ctx, `UPDATE item_variants SET is_active = 0, retired_with_item = 0, updated_at = datetime('now') WHERE id = ?`, variantID); err != nil {
		return fmt.Errorf("deactivate variant: %w", err)
	}
	return nil
}

func (r *CatalogRepo) CreateItem(ctx context.Context, in catalogtypes.ItemInput) (string, error) {
	// ut-docs#5871: the single-line name rule, before the blank check so a
	// whitespace-only name stays "name required" and never inserts blank.
	name, err := CheckSingleLineName(in.Name)
	if err != nil {
		return "", err
	}
	in.Name = name
	if in.Name == "" {
		return "", errors.New("name required")
	}
	if in.Unit == "" {
		in.Unit = "each"
	}
	if in.ID == "" {
		in.ID = uuid.NewString()
	}
	// ut-docs#3087: a blank SKU gets a generated, readable one (never the
	// item's UUID — ut-docs#1176); see insertItemRow.
	if err := insertItemRow(ctx, r.db, &in); err != nil {
		return "", err
	}
	// Without this, a newly created item has NO row in inventory at all
	// (RecordStockMovement's UPDATE can't create one, only adjust an
	// existing one) — invisible on the Inventory page until some other
	// stock action happened to touch it first. Confirmed live: an item
	// added through this form showed up in the catalog list but nowhere in
	// Inventory. Genuinely best-effort, not just in name: the item is
	// already committed and perfectly usable for sale without a stock
	// row (stock tracking is opt-in), so a failure here — e.g. no
	// stock_locations table at all, a legitimately stockless deployment —
	// must never fail item creation itself, only get logged.
	// ut-docs#1850: an item created stock_untracked gets NO inventory row
	// at all, not even the usual zero-quantity placeholder — the whole
	// point of the flag is that this item never appears in Inventory.
	if !in.StockUntracked {
		if err := r.ensureInventoryRow(ctx, in.ID, ""); err != nil {
			logging.L().Warnf("catalog: create item %s: inventory row not created: %v", in.ID, err)
		}
	}
	return in.ID, nil
}

// ensureInventoryRow creates a zero-quantity inventory row for a new item or
// variant (exactly one of itemID/variantID set) at the default stock
// location, if one doesn't already exist. See CreateItem/CreateVariant.
func (r *CatalogRepo) ensureInventoryRow(ctx context.Context, itemID, variantID string) error {
	return ensureInventoryRowExec(ctx, r.db, itemID, variantID)
}

// ensureInventoryRowExec is ensureInventoryRow's actual logic, generalized to
// run against either the repo's *sql.DB (ensureInventoryRow's caller) or a
// caller-supplied *sql.Tx (CreateItemTx) — both satisfy database/sql's
// ExecContext/QueryRowContext, so a plain execer interface covers both
// without duplicating the statements.
//
// ut-docs#1850 (review): the insert is guarded by its own NOT EXISTS, not by
// INSERT OR IGNORE against ux_inventory_item. That index is
// UNIQUE(item_id, variant_id, location_id) and SQLite treats NULLs as
// DISTINCT in a unique index — every row this helper writes has exactly one
// of item_id/variant_id NULL by the table's own CHECK constraint, so the
// index NEVER fires for it and OR IGNORE silently ignored nothing. The
// "if one doesn't already exist" in the doc comment above was therefore not
// true: a second call for the same item duplicated the row (and with it the
// item's on-hand quantity, which ListStockLevels/DeadStock/StockForExport
// all SUM). Harmless while the only caller was create-once, but this card
// added a second caller (updateItemExec, restoring the row for an item
// switched back to tracked) that calls it repeatedly. `IS` rather than `=`
// so the NULL half of the key compares NULL-safely; one statement rather
// than SELECT-then-INSERT so there is no check-then-act window.
func ensureInventoryRowExec(ctx context.Context, ex execer, itemID, variantID string) error {
	var locationID string
	err := ex.QueryRowContext(ctx, `SELECT id FROM stock_locations WHERE name = 'Main' OR id = 'loc_main' ORDER BY id LIMIT 1`).Scan(&locationID)
	if errors.Is(err, sql.ErrNoRows) {
		locationID = "loc_main"
		if _, err := ex.ExecContext(ctx, `INSERT INTO stock_locations (id, name) VALUES (?, ?)`, locationID, "Main"); err != nil {
			return fmt.Errorf("create default location: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("find default location: %w", err)
	}
	_, err = ex.ExecContext(ctx, `
INSERT INTO inventory (id, item_id, variant_id, location_id, quantity)
SELECT ?, ?, ?, ?, 0
WHERE NOT EXISTS (
    SELECT 1 FROM inventory
    WHERE item_id IS ? AND variant_id IS ? AND location_id = ?
)
`, uuid.NewString(), nullIfEmpty(itemID), nullIfEmpty(variantID), locationID,
		nullIfEmpty(itemID), nullIfEmpty(variantID), locationID)
	if err != nil {
		return fmt.Errorf("insert inventory row: %w", err)
	}
	return nil
}

// insertItemRow holds the only items-table insert (ut-docs#3087): CreateItem
// and CreateItemTx both go through it, so no item is ever stored without
// a SKU. A blank (or whitespace) in.SKU is replaced by nextItemSKU's
// readable SKU and written back to in; if a concurrent insert claims that
// SKU first, it generates again (bounded). An explicit SKU that is already
// taken returns ErrSKUExists and is never replaced.
func insertItemRow(ctx context.Context, q dbExecutor, in *catalogtypes.ItemInput) error {
	if !catalogtypes.ValidNetQuantity(in.NetQuantityValue, in.NetQuantityUnit) {
		return ErrInvalidNetQuantity
	}
	itemType, ok := catalogtypes.NormalizeItemType(in.ItemType)
	if !ok {
		return ErrInvalidItemType
	}
	in.ItemType = itemType
	active := 1
	if !in.IsActive {
		active = 0
	}
	autoSKU := isBlankSKU(in.SKU)
	for attempt := 1; ; attempt++ {
		if autoSKU {
			sku, err := nextItemSKU(ctx, q, in.CategoryID, nil)
			if err != nil {
				return fmt.Errorf("generate item sku: %w", err)
			}
			in.SKU = sku
		}
		_, err := q.ExecContext(ctx, `
INSERT INTO items (id, sku, name, description, category_id, brand_id, unit, base_price, tax_code_id, is_active, is_weighed, stock_untracked, age_restricted, item_type, color, net_quantity_value, net_quantity_unit)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, in.ID, in.SKU, in.Name, in.Description, nullable(in.CategoryID), nullable(in.BrandID), in.Unit, in.BasePrice, nullable(in.TaxCodeID), active, boolToInt(in.IsWeighed), boolToInt(in.StockUntracked), boolToInt(in.AgeRestricted), in.ItemType, nullableString(in.Color), nullableInt64(in.NetQuantityValue), nullable(in.NetQuantityUnit))
		if err == nil {
			return nil
		}
		if !isUniqueViolation(err) {
			return fmt.Errorf("insert item: %w", err)
		}
		// Only a clash on items.sku is an SKU problem; a duplicate id (PK)
		// is not, and generating again would not help.
		if !strings.Contains(err.Error(), "items.sku") {
			return fmt.Errorf("insert item: %w", err)
		}
		if !autoSKU || attempt >= maxAutoSKUAttempts {
			return ErrSKUExists
		}
	}
}

// execer is satisfied by both *sql.DB and *sql.Tx — lets a single statement
// helper run against whichever handle the caller already holds, without a
// separate copy of the query text per handle type (guard-data-access.sh
// still sees exactly one place these statements live).
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// resolveCurrentPriceExec is POSRepo.ResolveCurrentPrice's execer-based
// twin (ut-docs#2314): same resolution order (an active price_history row
// wins over the configured base_price/item_variants.price), generalized
// over execer so a catalog write path can read the PRE-UPDATE resolved
// price inside the SAME transaction as the write it's guarding — race
// safety, not a second, separately-timed read (see
// UpdateItemReturningWasActive's doc comment, ut-docs#1399, for why a
// read-then-write split is the exact bug shape this avoids).
//
// Unlike ResolveCurrentPrice, this deliberately carries no is_active
// filter on the base_price/item_variants.price fallback — same reasoning
// ItemCurrentPrices' own doc comment gives: this is "what was the price
// before this edit," not a sellability check, and an update can itself be
// the one reactivating the row. ok is false when neither a price_history
// row nor a matching items/item_variants row exists at all (id not
// found) — callers treat that the same conservative way
// UpdateItemReturningWasActive already treats a failed wasActive probe:
// skip the price-history append rather than fail the whole write.
func resolveCurrentPriceExec(ctx context.Context, ex execer, itemID, variantID string) (price int64, ok bool, err error) {
	column, id := "item_id", itemID
	if variantID != "" {
		column, id = "variant_id", variantID
	}
	row := ex.QueryRowContext(ctx, fmt.Sprintf(`
SELECT price FROM price_history
WHERE %s = ?
  AND datetime(starts_at) <= CURRENT_TIMESTAMP
  AND (ends_at IS NULL OR datetime(ends_at) > CURRENT_TIMESTAMP)
ORDER BY datetime(starts_at) DESC, rowid DESC
LIMIT 1
`, column), id)
	if err := row.Scan(&price); err == nil {
		return price, true, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, fmt.Errorf("lookup price_history: %w", err)
	}

	var configuredErr error
	if variantID != "" {
		configuredErr = ex.QueryRowContext(ctx, `SELECT price FROM item_variants WHERE id = ?`, variantID).Scan(&price)
	} else {
		configuredErr = ex.QueryRowContext(ctx, `SELECT base_price FROM items WHERE id = ?`, itemID).Scan(&price)
	}
	if errors.Is(configuredErr, sql.ErrNoRows) {
		return 0, false, nil
	}
	if configuredErr != nil {
		return 0, false, fmt.Errorf("load configured price: %w", configuredErr)
	}
	return price, true, nil
}

// appendPriceHistoryItemExec/appendPriceHistoryVariantExec are
// POSRepo.AppendPriceHistoryItem/Variant's execer-based twins (ut-docs#2314):
// same "close the currently active row, insert a new one starting now"
// shape (including the starts_at-bounded close that leaves a future-dated
// SCHEDULED row alone — see AppendPriceHistoryItem's own doc comment),
// except this never opens its own transaction — the caller already holds
// one (extending it, per ut-docs#1399's race-safety precedent, rather than
// adding a second transaction that could race the caller's own write).
func appendPriceHistoryItemExec(ctx context.Context, ex execer, itemID string, price int64, startsAt time.Time) error {
	ts := startsAt.Format(time.RFC3339)
	if _, err := ex.ExecContext(ctx, `UPDATE price_history SET ends_at = ? WHERE item_id = ? AND ends_at IS NULL AND datetime(starts_at) <= datetime(?)`, ts, itemID, ts); err != nil {
		return fmt.Errorf("close previous price: %w", err)
	}
	if _, err := ex.ExecContext(ctx, `INSERT INTO price_history(id, item_id, price, starts_at) VALUES(?,?,?,?)`, uuid.New().String(), itemID, price, ts); err != nil {
		return fmt.Errorf("insert price_history: %w", err)
	}
	return nil
}

func appendPriceHistoryVariantExec(ctx context.Context, ex execer, variantID string, price int64, startsAt time.Time) error {
	ts := startsAt.Format(time.RFC3339)
	if _, err := ex.ExecContext(ctx, `UPDATE price_history SET ends_at = ? WHERE variant_id = ? AND ends_at IS NULL AND datetime(starts_at) <= datetime(?)`, ts, variantID, ts); err != nil {
		return fmt.Errorf("close previous price: %w", err)
	}
	if _, err := ex.ExecContext(ctx, `INSERT INTO price_history(id, variant_id, price, starts_at) VALUES(?,?,?,?)`, uuid.New().String(), variantID, price, ts); err != nil {
		return fmt.Errorf("insert price_history: %w", err)
	}
	return nil
}

// recordPriceChangeExec is the shared "only touch price_history when the
// price actually changed" gate every write path that can change an item's
// or variant's price needs (ut-docs#2314: the catalog item/variant edit
// form, and the cloud's SetItemPrice directive) — a no-op when oldPrice
// (the caller's already resolveCurrentPriceExec-read PRE-write price)
// equals newPrice, so an unrelated field edit (rename, category change,
// …) never inserts a spurious price_history row. Exactly one of
// itemID/variantID must be set, same contract as
// resolveCurrentPriceExec/ResolveCurrentPrice.
func recordPriceChangeExec(ctx context.Context, ex execer, itemID, variantID string, oldPrice, newPrice int64, now time.Time) error {
	if oldPrice == newPrice {
		return nil
	}
	if variantID != "" {
		return appendPriceHistoryVariantExec(ctx, ex, variantID, newPrice, now)
	}
	return appendPriceHistoryItemExec(ctx, ex, itemID, newPrice, now)
}

// CreateItemTx is CreateItem's item insert, run inside a caller-supplied
// transaction instead of autocommitting on its own — additive alongside
// CreateItem (ut-docs#310), which keeps its existing autocommit behavior
// for its other callers unchanged. The inventory-row step stays exactly as
// best-effort as CreateItem's own (logged, never fails item creation): a
// stockless deployment — no stock_locations table at all — must still be
// able to import a catalog, same as it can today (see
// TestCreateItem_SucceedsWithoutStockLocationsTable and
// TestImport_LocationLookupFailureWarnsStockNotCarried, both of which rely
// on that). What the transaction actually buys is the item + inventory row
// + a subsequent same-tx stock movement landing or rolling back together —
// see the import commit loop in internal/pages/import_page.go.
func (r *CatalogRepo) CreateItemTx(ctx context.Context, tx *sql.Tx, in catalogtypes.ItemInput) (string, error) {
	// ut-docs#5871: the single-line name rule, before the blank check so a
	// whitespace-only name stays "name required" and never inserts blank.
	name, err := CheckSingleLineName(in.Name)
	if err != nil {
		return "", err
	}
	in.Name = name
	if in.Name == "" {
		return "", errors.New("name required")
	}
	if in.Unit == "" {
		in.Unit = "each"
	}
	if in.ID == "" {
		in.ID = uuid.NewString()
	}
	// ut-docs#3087: same blank-SKU fill as CreateItem, read inside tx so an
	// import's earlier rows in the same transaction count as taken.
	// ut-docs#1510: an explicit SKU that is already in use comes back as
	// ErrSKUExists, so the importer shows its clean "already in catalog"
	// skip rather than a raw failed row.
	if err := insertItemRow(ctx, tx, &in); err != nil {
		return "", err
	}
	// Same reasoning as CreateItem: the item is already valid and sellable
	// without a stock row (stock tracking is opt-in), so this must never
	// fail — or roll back — item creation, only get logged. ut-docs#1850:
	// stock_untracked skips the row entirely, same as CreateItem.
	if !in.StockUntracked {
		if err := ensureInventoryRowExec(ctx, tx, in.ID, ""); err != nil {
			logging.L().Warnf("catalog: create item %s: inventory row not created: %v", in.ID, err)
		}
	}
	return in.ID, nil
}

// EnsureDefaultThumbnail gives an item a thumbnail (item_images, role=
// thumbnail) IF it has none — never overwrites an existing row, whatever
// put it there. Used by the catalog importer (ut-docs#1189 Phase 1) to
// fall back a freshly imported, imageless item to a bundled generic
// category icon rather than leaving it a blank tile; path is the caller's
// already-resolved "/public/assets/..." value (see
// catimport.IconMatcher.IconPath) — this method does no icon selection of
// its own, only the existence-gated insert, same division of labor as the
// rest of this package (catimport stays a pure, DB-free parser).
//
// See SetItemThumbnail below for the unconditional-overwrite counterpart
// a real photo upload needs — an item that only ever got here via THIS
// method (no operator upload has happened yet) has nothing worth
// protecting, which is exactly when SetItemThumbnail's overwrite is safe.
//
// Deliberately run OUTSIDE any item-creation transaction, the same
// after-commit placement CreateItemTx's own doc comment describes for
// barcode attach: it's a separate, best-effort concern the caller should
// log-and-continue on failure, never roll the item itself back for.
func (r *CatalogRepo) EnsureDefaultThumbnail(ctx context.Context, itemID, path string) error {
	if itemID == "" || path == "" {
		return errors.New("itemID and path required")
	}
	// A single atomic INSERT OR IGNORE (ut-docs#1871): the old SELECT-then-
	// INSERT let two concurrent calls for the same item both see "no
	// thumbnail" and both INSERT, producing two role='thumbnail' rows. The
	// ux_item_images_thumbnail_once unique index (item_id, role) now makes
	// a second INSERT a constraint violation instead of a silent duplicate;
	// OR IGNORE turns that violation into exactly this function's own
	// "already has a thumbnail — never overwrite it" no-op.
	//
	// ut-docs#3584: an item that already has an icon id (items.icon) has a
	// picture, so the placeholder fills only an item with none.
	if _, err := r.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO item_images (id, item_id, path, role)
		 SELECT ?, ?, ?, 'thumbnail'
		 WHERE NOT EXISTS (SELECT 1 FROM items WHERE id = ? AND COALESCE(icon, '') <> '')`,
		uuid.NewString(), itemID, path, itemID,
	); err != nil {
		return fmt.Errorf("insert placeholder thumbnail: %w", err)
	}
	return nil
}

// ItemThumbnailFor returns one item's thumbnail path (item_images,
// role=thumbnail), or "" if it has none — the single-item counterpart to
// ItemThumbnails below, mirroring ItemBarcodesFor/ItemVariantsFor for a
// row-level OOB mutation response (ut-docs#1842) that doesn't need the
// whole-table map.
func (r *CatalogRepo) ItemThumbnailFor(ctx context.Context, itemID string) (string, error) {
	var path string
	err := r.db.QueryRowContext(ctx,
		`SELECT path FROM item_images WHERE item_id = ? AND role = 'thumbnail' LIMIT 1`, itemID,
	).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return path, nil
}

// ItemThumbnailsFor returns the current thumbnail path (item_images,
// role=thumbnail) of each of itemIDs, keyed by item id, in one query -- the
// batch counterpart to ItemThumbnailFor for a caller holding a handful of
// ids (a recalled held sale's lines, ut-docs#4958) that would otherwise pay
// one query per line or load the whole-table ItemThumbnails map. An id with
// no thumbnail row has no entry; empty input returns an empty map without
// touching the database.
func (r *CatalogRepo) ItemThumbnailsFor(ctx context.Context, itemIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT item_id, path FROM item_images WHERE role = 'thumbnail' AND item_id IN (?`+strings.Repeat(",?", len(itemIDs)-1)+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil, err
		}
		out[id] = path
	}
	return out, rows.Err()
}

// SetItemThumbnail unconditionally sets an item's thumbnail (item_images,
// role=thumbnail) to path — updating an existing row if one exists,
// inserting one if not. Unlike EnsureDefaultThumbnail above, this DOES
// overwrite — what a real photo (manual upload, or a barcode-lookup match)
// is supposed to do, replacing whatever placeholder or older photo was
// there; photos now go through SetItemPhoto (ut-docs#3601), which also keeps
// the icon. Review finding F2/F7 (ut-docs#1189): before this method
// existed, the manual upload handler
// (internal/pages/catalog/handlers.go's POST /api/catalog/item/image and
// saveLookupImage) wrote ONLY the thumb.png file, never touching
// item_images at all — so the admin Catalog table (which resolves a
// thumbnail by checking the file on disk) showed the new photo, but the
// POS sale-screen grid, basket, self-order kiosk and search suggestions
// (which all resolve via item_images/ImageURL, see internal/data's own
// SELECT ... item_images JOINs) kept showing whatever was there before —
// an imported item's placeholder icon, forever, with no in-app way to
// clear it. See internal/data/shortcuts_repo.go's own doc comment for the
// same gap independently observed from the shortcuts-button angle.
//
// ut-docs#3601: a library tile written here replaces BOTH the thumbnail and
// items.icon (SetItemPicture(path, "")) — it must not leave an older icon
// drawn over the tile it chose (iconid.Resolve: tile + icon → icon). An
// uploaded photo goes through SetItemPhoto, which keeps the icon. The till
// picker's library pick is PickItemIcon (ut-docs#4846), which does not
// replace a photo.
func (r *CatalogRepo) SetItemThumbnail(ctx context.Context, itemID, path string) error {
	if itemID == "" || path == "" {
		return errors.New("itemID and path required")
	}
	return r.SetItemPicture(ctx, itemID, path, "")
}

// PickItemIcon is the till picker's library pick (ut-docs#4846, owner
// decision C): on an item with an uploaded photo only items.icon is written
// (the photo keeps showing; the icon is its fallback once the photo is
// removed); otherwise the tile replaces the thumbnail and clears the icon,
// as SetItemThumbnail does. The id-less generic tile cannot be stored as an
// icon, so on a photo item it writes nothing. tilePath must be a library tile
// (the handler passes catimport.IconPath). keptPhoto reports that the photo
// was kept, so the caller must not delete its file. The photo check and the
// write share one transaction, so a photo uploaded meanwhile is never
// overwritten with a stale path.
func (r *CatalogRepo) PickItemIcon(ctx context.Context, itemID, tilePath string) (keptPhoto bool, err error) {
	if itemID == "" || !iconid.IsLibraryTile(tilePath) {
		return false, fmt.Errorf("pick item icon: %q is not a library tile", tilePath)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("pick item icon: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var thumb string
	err = tx.QueryRowContext(ctx, `SELECT
	        COALESCE((SELECT path FROM item_images WHERE item_id = items.id AND role = 'thumbnail' LIMIT 1), '')
	        FROM items WHERE id = ?`, itemID).Scan(&thumb)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrItemNotFound
	}
	if err != nil {
		return false, fmt.Errorf("pick item icon: read: %w", err)
	}
	if photo := thumb != "" && !iconid.IsLibraryTile(thumb); photo {
		keptPhoto = true
		if id := iconid.IDForAssetPath(tilePath); id != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE items SET icon = ? WHERE id = ?`, id, itemID); err != nil {
				return false, fmt.Errorf("pick item icon: icon: %w", err)
			}
		}
	} else if err := setItemPictureExec(ctx, tx, itemID, tilePath, ""); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("pick item icon: commit: %w", err)
	}
	return keptPhoto, nil
}

// SetItemPhoto stores an uploaded photo (/public/assets/items/<id>/thumb.png)
// as the item's thumbnail and KEEPS its icon id (ut-docs#3601, the item
// counterpart of storeCategoryPhoto's ut-docs#3585 rule): the photo shows,
// the icon is the fallback once the photo is removed. A lone library tile
// in the thumbnail row (an older pick or the importer's placeholder) is
// carried into items.icon as its id, or uploading over it would lose it.
// path must be a photo, not a library tile (refused when it maps to an icon
// id: a tile path with an icon kept would draw the icon instead). The till
// picker's library pick still uses SetItemThumbnail, which replaces both.
func (r *CatalogRepo) SetItemPhoto(ctx context.Context, itemID, path string) error {
	path = strings.TrimSpace(path)
	if itemID == "" || path == "" {
		return errors.New("itemID and path required")
	}
	if iconid.IDForAssetPath(path) != "" {
		return fmt.Errorf("%q is a library tile, not a photo", path)
	}
	return r.writeItemPhotoKeepingIcon(ctx, itemID, path)
}

// ClearItemPhoto removes the item's thumbnail row and keeps its icon id
// (the same carry-over of a lone library tile's id) — set_catalog_image's
// clear, my.'s "remove the image" (ut-docs#3601). The till's own "No image"
// is ClearItemThumbnail, which clears both. Unknown item: ErrItemNotFound.
func (r *CatalogRepo) ClearItemPhoto(ctx context.Context, itemID string) error {
	if itemID == "" {
		return errors.New("itemID required")
	}
	return r.writeItemPhotoKeepingIcon(ctx, itemID, "")
}

// writeItemPhotoKeepingIcon is both: one tx reading the item's icon and
// thumbnail, then setItemPictureExec(path, keptIcon).
func (r *CatalogRepo) writeItemPhotoKeepingIcon(ctx context.Context, itemID, path string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("item photo: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var icon, thumb string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(icon,''),
	        COALESCE((SELECT path FROM item_images WHERE item_id = items.id AND role = 'thumbnail' LIMIT 1), '')
	        FROM items WHERE id = ?`, itemID).Scan(&icon, &thumb)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrItemNotFound
	}
	if err != nil {
		return fmt.Errorf("item photo: read: %w", err)
	}
	keep := icon
	if keep == "" {
		keep = iconid.IDForAssetPath(thumb)
	}
	if err := setItemPictureExec(ctx, tx, itemID, path, keep); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("item photo: commit: %w", err)
	}
	return nil
}

// SetItemPicture stores an item's picture columns in one transaction
// (ut-docs#3584, the item counterpart of SetCategoryPicture): an image path
// in its item_images thumbnail row and an icon id in items.icon ("lucide:beer",
// contract §0.12). Both may be set (ut-docs#3585, #3601); each "" clears
// that side, so both "" clears the picture (no thumbnail row, NULL icon).
// Display is decided by iconid.Resolve / Picture. A malformed icon id is
// refused; an unknown item is ErrItemNotFound. Validating the path (a
// written upload, a library key) is the handler's job.
func (r *CatalogRepo) SetItemPicture(ctx context.Context, itemID, imagePath, icon string) error {
	imagePath, icon = strings.TrimSpace(imagePath), strings.TrimSpace(icon)
	if icon != "" && !iconid.ValidFormat(icon) {
		return fmt.Errorf("icon %q is not a valid icon id", icon)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set item picture: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := setItemPictureExec(ctx, tx, itemID, imagePath, icon); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set item picture: commit: %w", err)
	}
	return nil
}

// setItemPictureExec is SetItemPicture's write, on a caller-held
// transaction (SaveItem's): items.icon, then the thumbnail row — upserted
// for a path, deleted otherwise.
func setItemPictureExec(ctx context.Context, ex execer, itemID, imagePath, icon string) error {
	res, err := ex.ExecContext(ctx, `UPDATE items SET icon = ? WHERE id = ?`, nullableString(icon), itemID)
	if err != nil {
		return fmt.Errorf("set item picture: icon: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrItemNotFound
	}
	if imagePath == "" {
		if _, err := ex.ExecContext(ctx, `DELETE FROM item_images WHERE item_id = ? AND role = 'thumbnail'`, itemID); err != nil {
			return fmt.Errorf("set item picture: clear thumbnail: %w", err)
		}
		return nil
	}
	// A single atomic upsert (ut-docs#1871): the old UPDATE-then-INSERT let
	// two concurrent calls for the same item both see the UPDATE affect 0
	// rows and both fall through to INSERT, producing two role='thumbnail'
	// rows — any reader doing SELECT ... LIMIT 1 with no ORDER BY then
	// answered nondeterministically. ON CONFLICT makes the whole
	// check-and-write one statement, so no interleaving of a second
	// concurrent call can land between the check and the write.
	if _, err := ex.ExecContext(ctx,
		`INSERT INTO item_images (id, item_id, path, role) VALUES (?, ?, ?, 'thumbnail')
		 ON CONFLICT DO UPDATE SET path = excluded.path`, // no target: the one-thumbnail-per-item unique index (016, partial since 119) decides
		uuid.NewString(), itemID, imagePath,
	); err != nil {
		return fmt.Errorf("upsert thumbnail: %w", err)
	}
	return nil
}

// ItemIcons returns every item's icon id (items.icon, migration 066,
// ut-docs#3584), active or not, keyed by item id; an item with no icon is
// absent. The batched counterpart of ItemIcon for tile lists (sale screen,
// self-order kiosk, catalog list), alongside ItemThumbnails. Untrusted on
// read: callers render an id only through iconid.AssetPath.
func (r *CatalogRepo) ItemIcons(ctx context.Context) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, icon FROM items WHERE icon IS NOT NULL AND icon <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, icon string
		if err := rows.Scan(&id, &icon); err != nil {
			return nil, err
		}
		out[id] = icon
	}
	return out, rows.Err()
}

// ItemIcon returns one item's icon id, "" for none or no such item.
func (r *CatalogRepo) ItemIcon(ctx context.Context, itemID string) (string, error) {
	var icon string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(icon, '') FROM items WHERE id = ?`, itemID).Scan(&icon)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return icon, err
}

// ItemThumbnails returns every item's current thumbnail path, active or not
// (built-in icon or uploaded photo — item_images.path is already the
// servable path either way), keyed by item id — it does not itself filter
// on items.is_active, so a caller that only wants active items' thumbnails
// should only look up IDs it already knows are active (loadShopItems does,
// via ListItems). Same one-query-for-all-items shape as
// ItemBarcodes/ItemVariants above, for callers building a list of tiles
// (e.g. the catalog list's initial render, ut-docs#1842; the self-order
// kiosk grid, ut-docs#1870) that would otherwise pay one query per item via
// ItemThumbnailPath. An item missing from the returned map has no
// thumbnail row at all — callers fall back to their own no-image handling
// (nothing to show), same as ItemThumbnailPath's ok=false case.
//
// (Merge note: #1842 and #1870 each independently added this exact method
// — same signature, same body — and both merged to main within minutes of
// each other, producing a duplicate-declaration compile break on main
// that neither PR's own CI ever saw in isolation. Deduped while merging
// main into ut-docs#1858's branch; this comment is the surviving copy.)
func (r *CatalogRepo) ItemThumbnails(ctx context.Context) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT item_id, path FROM item_images WHERE role = 'thumbnail'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil, err
		}
		out[id] = path
	}
	return out, rows.Err()
}

// ItemThumbnailPath returns an item's current thumbnail path, if it has
// one. ok is false when the item has no item_images/thumbnail row at all
// (never uploaded, never given a placeholder) — the catalog image picker
// (ut-docs#1844) uses this to distinguish "no image set" from a
// (theoretically) empty path, and to preselect the currently-assigned
// built-in icon when one is set.
func (r *CatalogRepo) ItemThumbnailPath(ctx context.Context, itemID string) (path string, ok bool, err error) {
	err = r.db.QueryRowContext(ctx,
		`SELECT path FROM item_images WHERE item_id = ? AND role = 'thumbnail' LIMIT 1`, itemID,
	).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read thumbnail: %w", err)
	}
	return path, true, nil
}

// ClearItemThumbnail removes an item's thumbnail row entirely (ut-docs#1844's
// picker "none" choice) — unlike SetItemThumbnail, there is no path to set
// afterward, so this deletes rather than updates. A no-op, not an error,
// when the item already has no thumbnail row (a double-click, a stale
// picker state).
//
// ut-docs#3584: this is the till picker's "No image": it clears an icon id
// my. set too (SetItemPicture with both ""), the way the category editor's
// does. The cloud's clear keeps the icon: ClearItemPhoto (ut-docs#3601).
func (r *CatalogRepo) ClearItemThumbnail(ctx context.Context, itemID string) error {
	if itemID == "" {
		return errors.New("itemID required")
	}
	if err := r.SetItemPicture(ctx, itemID, "", ""); err != nil && !errors.Is(err, ErrItemNotFound) {
		return fmt.Errorf("clear thumbnail: %w", err)
	}
	return nil
}

// ItemCostPrice returns the item's cost price in minor units (0 = unset).
func (r *CatalogRepo) ItemCostPrice(ctx context.Context, itemID string) (int64, error) {
	var cost sql.NullInt64
	err := r.db.QueryRowContext(ctx, `SELECT cost_price FROM items WHERE id = ?`, itemID).Scan(&cost)
	if err != nil {
		return 0, err
	}
	return cost.Int64, nil
}

// SetItemPrice updates just the selling price (minor units) — the cloud's
// remote price directive (ADR-0018); everything else on the item is
// untouched. The id may be an item OR a variant (the snapshot lists both);
// a miss on both reports "item not found" so the directive result says WHY.
//
// ut-docs#2314: same price_history obligation as
// UpdateItemReturningWasActive/UpdateVariant above — a directive that only
// writes base_price/item_variants.price is invisible at checkout whenever
// an active price_history row exists. Wrapped in one transaction (again
// free BEGIN IMMEDIATE race-safety via the DSN's _txlock=immediate) so both
// branches' pre-write resolved-price reads happen atomically with whichever
// UPDATE actually matches.
func (r *CatalogRepo) SetItemPrice(ctx context.Context, itemID string, priceMinor int64) error {
	if itemID == "" {
		return errors.New("id required")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set item price: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Resolve both the item and (should the id turn out to be a variant's)
	// the variant branch's pre-write price up front, before either UPDATE
	// runs — id collisions between the two tables don't happen in practice
	// (see the fallback shape below), so at most one of these ever
	// resolves to priceKnown=true, and reading both here keeps the "read
	// OLD price before the write" ordering correct without a second read
	// after learning which branch matched.
	oldItemPrice, itemPriceKnown, _ := resolveCurrentPriceExec(ctx, tx, itemID, "")
	oldVariantPrice, variantPriceKnown, _ := resolveCurrentPriceExec(ctx, tx, "", itemID)

	res, err := tx.ExecContext(ctx, `UPDATE items SET base_price = ?, updated_at = datetime('now') WHERE id = ?`, priceMinor, itemID)
	if err != nil {
		return fmt.Errorf("set item price: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if itemPriceKnown {
			if err := recordPriceChangeExec(ctx, tx, itemID, "", oldItemPrice, priceMinor, time.Now()); err != nil {
				return fmt.Errorf("set item price: record price change: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("set item price: commit: %w", err)
		}
		return nil
	}

	res, err = tx.ExecContext(ctx, `UPDATE item_variants SET price = ?, updated_at = datetime('now') WHERE id = ? AND is_active = 1`, priceMinor, itemID)
	if err != nil {
		return fmt.Errorf("set variant price: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("item not found")
	}
	if variantPriceKnown {
		if err := recordPriceChangeExec(ctx, tx, "", itemID, oldVariantPrice, priceMinor, time.Now()); err != nil {
			return fmt.Errorf("set variant price: record price change: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set variant price: commit: %w", err)
	}
	return nil
}

// FindActiveItemByName returns the id of an active item with this exact
// name, if any — the idempotency check for the cloud's create directive
// (a retried create must not duplicate the item).
func (r *CatalogRepo) FindActiveItemByName(ctx context.Context, name string) (string, bool, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM items WHERE name = ? AND is_active = 1 LIMIT 1`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("find item by name: %w", err)
	}
	return id, true, nil
}

// SetItemName renames an item (or, on fall-through, a variant) — the cloud's
// remote rename directive (ADR-0018). Same shape as SetItemPrice.
func (r *CatalogRepo) SetItemName(ctx context.Context, id, name string) error {
	if id == "" || strings.TrimSpace(name) == "" {
		return errors.New("id and name required")
	}
	// One transaction: the stored name is read for the legacy-tolerance
	// comparison (ut-docs#5871) and the rename lands with it.
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set item name: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var stored string
	err = tx.QueryRowContext(ctx, `SELECT name FROM items WHERE id = ?`, id).Scan(&stored)
	switch {
	case err == nil:
		n, err := checkReceivedName(&stored, name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE items SET name = ?, updated_at = datetime('now') WHERE id = ?`, n, id); err != nil {
			return fmt.Errorf("set item name: %w", err)
		}
		// Only the cloud's rename directive comes here (ut-docs#8365).
		if n != stored {
			if err := clearStaleAllergensTx(ctx, tx, AllergenItem, id); err != nil {
				return err
			}
		}
		return commitSetName(tx, "set item name")
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("set item name: %w", err)
	}
	err = tx.QueryRowContext(ctx, `SELECT name FROM item_variants WHERE id = ? AND is_active = 1`, id).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("item not found")
	}
	if err != nil {
		return fmt.Errorf("set variant name: %w", err)
	}
	n, err := checkReceivedName(&stored, name)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE item_variants SET name = ?, updated_at = datetime('now') WHERE id = ? AND is_active = 1`, n, id); err != nil {
		return fmt.Errorf("set variant name: %w", err)
	}
	if n != stored {
		if err := clearStaleAllergensTx(ctx, tx, AllergenVariant, id); err != nil {
			return err
		}
	}
	return commitSetName(tx, "set variant name")
}

func commitSetName(tx *sql.Tx, what string) error {
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: commit: %w", what, err)
	}
	return nil
}

// SetItemCostPrice records what the shop pays for the item (minor units) —
// the input the margin report needs.
func (r *CatalogRepo) SetItemCostPrice(ctx context.Context, itemID string, costMinor int64) error {
	if itemID == "" {
		return errors.New("id required")
	}
	_, err := r.db.ExecContext(ctx, `UPDATE items SET cost_price = ?, updated_at = datetime('now') WHERE id = ?`, costMinor, itemID)
	return err
}

// ItemLeadTimeDays returns the item's configured reorder lead time in days
// (0 = unset) — the inventory page's warn/reorder-suggestion thresholds
// fall back to their flat defaults when this is 0.
func (r *CatalogRepo) ItemLeadTimeDays(ctx context.Context, itemID string) (int, error) {
	var days int
	err := r.db.QueryRowContext(ctx, `SELECT lead_time_days FROM items WHERE id = ?`, itemID).Scan(&days)
	if err != nil {
		return 0, err
	}
	return days, nil
}

// SetItemLeadTimeDays records how many days it takes to receive a reorder
// for this item (universaltill/ut-docs#85).
func (r *CatalogRepo) SetItemLeadTimeDays(ctx context.Context, itemID string, days int) error {
	if itemID == "" {
		return errors.New("id required")
	}
	_, err := r.db.ExecContext(ctx, `UPDATE items SET lead_time_days = ?, updated_at = datetime('now') WHERE id = ?`, days, itemID)
	return err
}

// ItemReorderLevel returns the item's configured reorder threshold (0 =
// unset) — GetLowStockItems and the stock table's "Reorder at" column both
// read this column directly (universaltill/ut-docs#2065).
func (r *CatalogRepo) ItemReorderLevel(ctx context.Context, itemID string) (int, error) {
	var level int
	err := r.db.QueryRowContext(ctx, `SELECT reorder_level FROM items WHERE id = ?`, itemID).Scan(&level)
	if err != nil {
		return 0, err
	}
	return level, nil
}

// setItemReorderLevelExec is the one UPDATE behind SetItemReorderLevel and
// SetItemReorderLevelTx.
func setItemReorderLevelExec(ctx context.Context, ex execer, itemID string, level int) error {
	if itemID == "" {
		return errors.New("id required")
	}
	_, err := ex.ExecContext(ctx, `UPDATE items SET reorder_level = ?, updated_at = datetime('now') WHERE id = ?`, level, itemID)
	return err
}

// SetItemReorderLevel records the stock quantity below which this item
// counts as low (universaltill/ut-docs#2065).
func (r *CatalogRepo) SetItemReorderLevel(ctx context.Context, itemID string, level int) error {
	return setItemReorderLevelExec(ctx, r.db, itemID, level)
}

// SetItemReorderLevelTx is SetItemReorderLevel inside the caller's
// transaction, so a catalogue import sets it atomically with CreateItemTx
// (ut-docs#2084).
func (r *CatalogRepo) SetItemReorderLevelTx(ctx context.Context, tx *sql.Tx, itemID string, level int) error {
	return setItemReorderLevelExec(ctx, tx, itemID, level)
}

func (r *CatalogRepo) UpdateItem(ctx context.Context, in catalogtypes.ItemInput) error {
	return updateItemExec(ctx, r.db, in)
}

// UpdateItemPartial applies a PARTIAL update to sku/description/unit/color/
// is_weighed/stock_untracked, read-modify-write in a single BEGIN IMMEDIATE
// transaction (ut-docs#2324 review finding S1; mirrors
// UpdateItemReturningWasActive's ut-docs#1399 reasoning above). A caller
// doing this as two separate calls — GetItem, then UpdateItem with the
// merged struct — has the same race UpdateItemReturningWasActive's own
// comment describes: a genuinely concurrent local edit to ANY other column
// (price, name, active state, category/brand/tax) landing between the read
// and the write would be silently reverted by this call's own stale read.
// BEGIN IMMEDIATE takes the write lock at BEGIN, before the read, so a
// concurrent writer blocks until this transaction commits instead.
//
// A nil pointer leaves that field exactly as read — never "cleared" or
// "false". Returns (false, nil) for an unknown itemID (GetItem's own
// missing-row convention), never an error, so callers can distinguish "not
// found" from a real failure.
func (r *CatalogRepo) UpdateItemPartial(ctx context.Context, itemID string, sku, description, unit, color *string, isWeighed, stockUntracked *bool) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("update item partial: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, ok, err := getItemExec(ctx, tx, itemID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if sku != nil {
		cur.SKU = *sku
	}
	redescribed := description != nil && strings.TrimSpace(*description) != strings.TrimSpace(cur.Description)
	if description != nil {
		cur.Description = *description
	}
	if unit != nil {
		cur.Unit = *unit
	}
	if color != nil {
		cur.Color = *color
	}
	if isWeighed != nil {
		cur.IsWeighed = *isWeighed
	}
	if stockUntracked != nil {
		cur.StockUntracked = *stockUntracked
	}
	if err := updateItemExec(ctx, tx, cur); err != nil {
		return false, err
	}
	// Only the cloud's update_item_details comes here (ut-docs#8365).
	if redescribed {
		if err := clearStaleAllergensTx(ctx, tx, AllergenItem, itemID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("update item partial: commit: %w", err)
	}
	return true, nil
}

// UpdateItemReturningWasActive wraps the read of the item's previous
// is_active state and the update itself in a single BEGIN IMMEDIATE
// transaction (ut-docs#1399, follow-up to ut-docs#1365). The catalog-update
// handler's OOB-mode decision — re-render the row in place, or APPEND a new
// row, because an inactive item has none rendered yet — is derived from
// that previous state. With the read outside the write (the original shape:
// GetItem then UpdateItem as two separate calls), two genuinely concurrent
// updates on the SAME item can both read the pre-update is_active before
// either write lands, so both decide APPEND and both emit a row — the
// server-side half of #1365's duplicate-row bug that a client-side
// double-click fix can't reach.
//
// BEGIN IMMEDIATE (the DSN's _txlock=immediate, ut-docs#311 — same idiom as
// AddBarcode's check-then-insert fix, ut-docs#304) takes the write lock at
// BEGIN, before the read runs, so a second concurrent call blocks until the
// first commits and then reads the ALREADY-updated is_active — it correctly
// sees the row as active and chooses in-place update, not another append.
func (r *CatalogRepo) UpdateItemReturningWasActive(ctx context.Context, in catalogtypes.ItemInput) (bool, error) {
	// Reject an input that is invalid on its face BEFORE opening the
	// transaction (review, ut-docs#1399). BEGIN IMMEDIATE takes the
	// database-wide write lock at BEGIN and waits up to busy_timeout(5000)
	// for it, so validating only inside updateItemExec would make a
	// malformed request queue behind a live sale's writer for up to five
	// seconds just to be told "id required" — and hold that lock itself
	// once acquired. UpdateItem's own validation is unchanged; this is the
	// same check run earlier, so the error text callers match on is too.
	if err := validateItemUpdate(in); err != nil {
		return true, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return true, fmt.Errorf("update item: begin: %w", err)
	}
	// No-op after a successful Commit (sql.ErrTxDone).
	defer func() { _ = tx.Rollback() }()
	// Same conservative default as the pre-fix handler: a read error (as
	// opposed to a clean "not found") is swallowed here, not propagated —
	// only the write's own error is a reason to fail the request.
	wasActive := true
	prevKnown := false
	if prev, ok, err := getItemExec(ctx, tx, in.ID); err == nil && ok {
		wasActive = prev.IsActive
		prevKnown = true
	}
	// ut-docs#2314: read the item's PRE-UPDATE resolved price (price_history-
	// aware, same resolution ItemCurrentPrices/ResolveCurrentPrice use) inside
	// this SAME transaction, before the write — same race-safety reasoning
	// this transaction already exists for above (ut-docs#1399): a second,
	// separately-timed read here would let a concurrent price edit on the
	// same item race the "did the price actually change" comparison below.
	// Same conservative swallow-the-read-error default as wasActive's own
	// probe just above: an unresolvable pre-update price (id not found) just
	// skips the price_history append, it never fails the item write itself.
	oldPrice, priceKnown, _ := resolveCurrentPriceExec(ctx, tx, in.ID, "")
	if err := updateItemExec(ctx, tx, in); err != nil {
		return true, err
	}
	// ut-docs#4348: the editor's Active switch carries to the variants, as
	// DeactivateItem/SaveItem do. Only when the previous state was really
	// read — the swallowed-read-error default above is a guess, not a fact
	// to cascade on.
	if prevKnown {
		if err := cascadeItemActiveToVariants(ctx, tx, in.ID, wasActive, in.IsActive); err != nil {
			return true, fmt.Errorf("update item: %w", err)
		}
	}
	if priceKnown {
		if err := recordPriceChangeExec(ctx, tx, in.ID, "", oldPrice, in.BasePrice, time.Now()); err != nil {
			return true, fmt.Errorf("update item: record price change: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return true, fmt.Errorf("update item: commit: %w", err)
	}
	return wasActive, nil
}

// validateItemUpdate is the item-update input validation shared by
// updateItemExec and UpdateItemReturningWasActive — the latter runs it
// before BEGIN so a malformed input never takes the write lock. Keeping one
// copy keeps the two paths' error text identical.
func validateItemUpdate(in catalogtypes.ItemInput) error {
	if in.ID == "" {
		return errors.New("id required")
	}
	if in.Name == "" {
		return errors.New("name required")
	}
	if !catalogtypes.ValidNetQuantity(in.NetQuantityValue, in.NetQuantityUnit) {
		return ErrInvalidNetQuantity
	}
	return nil
}

// updateItemExec is UpdateItem's actual logic, generalized over the execer
// interface (see ensureInventoryRowExec) so UpdateItemReturningWasActive can
// run it against a caller-held *sql.Tx instead of the repo's *sql.DB.
func updateItemExec(ctx context.Context, ex execer, in catalogtypes.ItemInput) error {
	if err := validateItemUpdate(in); err != nil {
		return err
	}
	itemType, ok := catalogtypes.NormalizeItemType(in.ItemType)
	if !ok {
		return ErrInvalidItemType
	}
	if in.Unit == "" {
		in.Unit = "each"
	}
	active := 1
	if !in.IsActive {
		active = 0
	}
	_, err := ex.ExecContext(ctx, `
UPDATE items
SET sku = COALESCE(NULLIF(?, ''), sku),
    name = ?,
    description = ?,
    category_id = ?,
    brand_id = ?,
    unit = ?,
    base_price = ?,
    tax_code_id = ?,
    is_active = ?,
    is_weighed = ?,
    stock_untracked = ?,
    age_restricted = ?,
    item_type = ?,
    color = ?,
    net_quantity_value = ?,
    net_quantity_unit = ?,
    updated_at = datetime('now')
WHERE id = ?
`, nullableString(in.SKU), in.Name, in.Description, nullable(in.CategoryID), nullable(in.BrandID), in.Unit, in.BasePrice, nullable(in.TaxCodeID), active, boolToInt(in.IsWeighed), boolToInt(in.StockUntracked), boolToInt(in.AgeRestricted), itemType, nullableString(in.Color), nullableInt64(in.NetQuantityValue), nullable(in.NetQuantityUnit), in.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrSKUExists
		}
		return fmt.Errorf("update item: %w", err)
	}
	// ut-docs#1850 (review): switching an item back to tracked has to be able
	// to give it the inventory row CreateItem skipped while it was untracked
	// — without this the item is missing from the Inventory screen entirely
	// (ListStockLevels JOINs inventory), not even listed at zero like every
	// other tracked item, until someone happens to record a goods-in for it.
	// INSERT OR IGNORE against ux_inventory_item, so re-saving an item that
	// already has a row is a no-op rather than a duplicate. Best-effort and
	// logged, exactly like CreateItem's own call: a stockless deployment (no
	// stock_locations table at all) must still be able to edit its catalog.
	if !in.StockUntracked {
		if err := ensureInventoryRowExec(ctx, ex, in.ID, ""); err != nil {
			logging.L().Warnf("catalog: update item %s: inventory row not created: %v", in.ID, err)
		}
	}
	return nil
}

func (r *CatalogRepo) CreateVariant(ctx context.Context, in catalogtypes.VariantInput) (string, error) {
	if in.ItemID == "" {
		return "", errors.New("item_id required")
	}
	if in.Name == "" {
		return "", errors.New("name required")
	}
	if in.ID == "" {
		in.ID = uuid.NewString()
	}
	active := 1
	if !in.IsActive {
		active = 0
	}
	// ut-docs#1900: a blank SKU gets a generated one. The manual add-variant
	// row has promised "auto if blank" (catalog.auto_if_blank) all along
	// while this stored NULL and generated nothing; the option-set generator
	// (OptionSetRepo.GenerateVariants) relies on every generated variant
	// carrying a real SKU, so the fix lands on this shared insert path and
	// covers both. A collision on the generated code is astronomically
	// unlikely (8 hex chars of a fresh UUID) but not impossible, so retry a
	// bounded number of times with a fresh code rather than assume it.
	autoSKU := strings.TrimSpace(in.SKU) == ""
	attempts := 1
	if autoSKU {
		attempts = 3
	}
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if autoSKU {
			in.SKU = generatedVariantSKU()
		}
		_, err = r.db.ExecContext(ctx, `
INSERT INTO item_variants (id, item_id, sku, name, price, cost_price, is_active)
VALUES (?, ?, ?, ?, ?, ?, ?)
`, in.ID, in.ItemID, nullableString(in.SKU), in.Name, in.Price, nullableInt64(in.CostPrice), active)
		if err == nil {
			break
		}
		if isUniqueViolation(err) {
			err = ErrSKUExists
			if autoSKU {
				continue
			}
		}
		break
	}
	if err != nil {
		if errors.Is(err, ErrSKUExists) {
			return "", ErrSKUExists
		}
		return "", fmt.Errorf("insert variant: %w", err)
	}
	// Same reasoning as CreateItem: without this a new variant has no
	// inventory row and is invisible on the Inventory page. Best-effort,
	// same as CreateItem — never fails variant creation itself.
	//
	// ut-docs#1850 (review): except when the PARENT item is stock_untracked.
	// The flag lives on the item, not the variant — CompleteSale already
	// resolves a variant line's tracked status through item_variants.item_id
	// (UntrackedByKey) — so a variant of an untracked item must not carry an
	// inventory row either. Without this check CreateItem correctly skips the
	// item's own row while every variant added afterwards quietly re-creates
	// exactly the rows the flag exists to prevent, and leaks them to
	// export/report plugins through StockForExport's variant half.
	//
	// Fail-safe in the same direction as sales.go's isUntracked: an
	// unreadable or missing parent flag is treated as TRACKED, so a lookup
	// problem can never silently stop tracking a variant's stock.
	parentUntracked := false
	if err := r.db.QueryRowContext(ctx, `SELECT stock_untracked FROM items WHERE id = ?`, in.ItemID).Scan(&parentUntracked); err != nil {
		parentUntracked = false
		if !errors.Is(err, sql.ErrNoRows) {
			logging.L().Warnf("catalog: create variant %s: parent stock-tracking flag unreadable, assuming tracked: %v", in.ID, err)
		}
	}
	if !parentUntracked {
		if err := r.ensureInventoryRow(ctx, "", in.ID); err != nil {
			logging.L().Warnf("catalog: create variant %s: inventory row not created: %v", in.ID, err)
		}
	}
	return in.ID, nil
}

// generatedVariantSKU is the short code CreateVariant assigns to a variant
// added with a blank SKU (ut-docs#1900): "VAR-" + the first 8 hex chars of a
// fresh UUID, upper-cased so it reads like the hand-typed SKUs around it.
func generatedVariantSKU() string {
	return "VAR-" + strings.ToUpper(uuid.NewString()[:8])
}

// UpdateVariant is UpdateItemReturningWasActive's variant counterpart for
// price_history (ut-docs#2314): wrapped in its own transaction (the DSN's
// _txlock=immediate, ut-docs#311, makes this BeginTx take the write lock at
// BEGIN same as UpdateItemReturningWasActive's does, so the same
// read-before-write race safety applies here for free) so the pre-update
// resolved price is read and, if it changed, the price_history append
// happens atomically with the write, not in a second racing transaction.
func (r *CatalogRepo) UpdateVariant(ctx context.Context, in catalogtypes.VariantInput) error {
	if in.ID == "" {
		return errors.New("id required")
	}
	if in.Name == "" {
		return errors.New("name required")
	}
	active := 1
	if !in.IsActive {
		active = 0
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("update variant: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Same conservative swallow-the-read-error default as
	// UpdateItemReturningWasActive's own price probe.
	oldPrice, priceKnown, _ := resolveCurrentPriceExec(ctx, tx, "", in.ID)
	// ut-docs#4348: the editor's variant form always posts its Active box,
	// so only a write that actually CHANGES is_active is an explicit
	// per-variant switch and clears retired_with_item; a price edit on a
	// variant retired with its item (box echoed unticked) keeps the flag,
	// so the variant still comes back when the item is switched on.
	// (SQLite evaluates the CASE against the pre-update is_active.)
	_, err = tx.ExecContext(ctx, `
UPDATE item_variants
SET sku = COALESCE(NULLIF(?, ''), sku),
    name = ?,
    price = ?,
    cost_price = ?,
    retired_with_item = CASE WHEN is_active = ? THEN retired_with_item ELSE 0 END,
    is_active = ?,
    updated_at = datetime('now')
WHERE id = ?
`, nullableString(in.SKU), in.Name, in.Price, nullableInt64(in.CostPrice), active, active, in.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrSKUExists
		}
		return fmt.Errorf("update variant: %w", err)
	}
	if priceKnown {
		if err := recordPriceChangeExec(ctx, tx, "", in.ID, oldPrice, in.Price, time.Now()); err != nil {
			return fmt.Errorf("update variant: record price change: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("update variant: commit: %w", err)
	}
	return nil
}

// normalizeBarcodeInput is AddBarcode's validation and symbology
// inference, shared with NormalizeBarcode.
func (r *CatalogRepo) normalizeBarcodeInput(ctx context.Context, in *catalogtypes.BarcodeInput) error {
	if in.Barcode == "" {
		return errors.New("barcode required")
	}
	if (in.ItemID == "" && in.VariantID == "") || (in.ItemID != "" && in.VariantID != "") {
		return errors.New("provide exactly one of item_id or variant_id")
	}
	in.BarcodeType = strings.TrimSpace(in.BarcodeType)
	if in.BarcodeType == "" {
		// Untyped inference (ADR-0059 Decision §3): match against the shop's
		// enabled symbologies via matchBarcode — the same helper the scan
		// path and canonicalBarcodeKey use, so AddBarcode, scanning and the
		// BarcodeExists/DeleteBarcode pre-checks can never disagree on what
		// a code means. Under the DEFAULT enabled set, every code that
		// resolved before this card still resolves — the recorded
		// barcode_type is just more specific now for shapes that used to
		// fall through to CODE128 (e.g. an 8-digit code is now EAN8, a
		// 14-digit GTIN is now GTIN14). barcode_type is write-only (never
		// read to drive scan behaviour, ADR-0059 §3), so this drift has no
		// resolution-behaviour impact — LookupKey still equals the typed
		// code for every one of these plain shapes.
		//
		// ut-docs#934 review finding F1: once a shop enables
		// EAN13_WEIGHT_PREFIX2X (prefix 20-29) or EAN13_PRICE_PREFIX02
		// (prefix 02), this untyped path classifies ANY check-digit-valid
		// EAN-13 in that prefix range as embedded-data first (specificity
		// order, ADR-0059 §3) — even a genuine plain retail product whose
		// EAN-13 happens to start with 20-29/02 — storing the zeroed
		// LookupKey instead of the code as typed. ut-docs#948 (the
		// forcePlainBarcode escape hatch on the catalog barcode-entry
		// forms, internal/pages/catalog/handlers.go) is that fast-follow —
		// an operator can now pass an explicit BarcodeType to take the
		// `else if EAN13` branch below instead of this one, before shops
		// can actually reach this state (SetEnabledBarcodeSymbologies
		// still has no non-production caller as of #948 — see #935).
		dec, enabledIDs, ok := r.matchBarcode(ctx, in.Barcode)
		if !ok {
			// Named rejection (ADR-0059 §3): say what was scanned and what is
			// enabled; write nothing. Only reachable once the shop disabled
			// the default catch-alls.
			return fmt.Errorf("%w: %q (enabled: %s)",
				ErrBarcodeNoSymbologyMatch, in.Barcode, strings.Join(enabledIDs, ", "))
		}
		in.BarcodeType = strings.ToUpper(dec.SymbologyID)
		// Store the decoded LookupKey (same value canonicalBarcodeKey would
		// compute for this code), not the raw scan. For a plain symbology
		// LookupKey == the typed code, so this is a no-op; for the two
		// embedded-data symbologies it is the zeroed template (prefix + item
		// code, weight/price and check digits zeroed) — storing the raw
		// label would pin the row to ONE specific label's weight/price and no
		// other label of the same item could ever resolve (ADR-0059 §3).
		in.Barcode = dec.LookupKey
	} else if strings.EqualFold(in.BarcodeType, "EAN13") {
		in.BarcodeType = "EAN13"
		if !validEAN13(in.Barcode) {
			return fmt.Errorf("%w %q: expected 13 digits with a valid check digit", ErrInvalidEAN13, in.Barcode)
		}
	}
	return nil
}

// NormalizeBarcode is AddBarcode's validation and symbology inference on
// its own (ut-docs#2838): it reads the shop's settings through the repo's
// own connection, so a caller that will hold a write transaction runs it
// first and then passes the result to AddNormalizedBarcodeTx.
func (r *CatalogRepo) NormalizeBarcode(ctx context.Context, in catalogtypes.BarcodeInput) (catalogtypes.BarcodeInput, error) {
	err := r.normalizeBarcodeInput(ctx, &in)
	return in, err
}

// NormalizeTypedBarcode is NormalizeBarcode for a barcode its producer
// already decoded (an ADR-0051 row's barcode_type, ut-docs#4525): in.Barcode
// is that decode's lookup key, so it is stored as typed, never re-matched —
// re-matching an embedded-data key (its check digit zeroed) decodes it a
// second time onto a different symbology, or none (ut-docs#936). The type
// must be one the shop has enabled, and in.Barcode exactly that type's
// lookup key; otherwise it is refused with ErrBarcodeNoSymbologyMatch.
func (r *CatalogRepo) NormalizeTypedBarcode(ctx context.Context, in catalogtypes.BarcodeInput) (catalogtypes.BarcodeInput, error) {
	in.BarcodeType = strings.ToUpper(strings.TrimSpace(in.BarcodeType))
	enabledIDs, err := r.settings.EnabledBarcodeSymbologies(ctx)
	if err != nil {
		logging.L().Warnf("catalog: typed barcode: enabled symbologies unavailable, using defaults: %v", err)
	}
	if !slices.Contains(enabledIDs, in.BarcodeType) || !barcode.Default().IsLookupKey(in.BarcodeType, in.Barcode) {
		return in, fmt.Errorf("%w: %q as %s (enabled: %s)",
			ErrBarcodeNoSymbologyMatch, in.Barcode, in.BarcodeType, strings.Join(enabledIDs, ", "))
	}
	return r.NormalizeBarcode(ctx, in)
}

// AddNormalizedBarcodeTx is AddBarcode's check-then-insert inside the
// caller's transaction, for an input NormalizeBarcode returned (an
// AI-agent item create attaches its barcode in the item's transaction, so
// a refused barcode rolls the whole batch back — ut-docs#2838). It reads
// only through tx.
func (r *CatalogRepo) AddNormalizedBarcodeTx(ctx context.Context, tx *sql.Tx, in catalogtypes.BarcodeInput) error {
	if in.Barcode == "" || in.BarcodeType == "" {
		return errors.New("add barcode: input not normalized")
	}
	return addBarcodeInTx(ctx, tx, in)
}

func (r *CatalogRepo) AddBarcode(ctx context.Context, in catalogtypes.BarcodeInput) error {
	if err := r.normalizeBarcodeInput(ctx, &in); err != nil {
		return err
	}
	// The availability check and the insert must be atomic (ut-docs#304):
	// without a transaction two concurrent callers can both pass the check,
	// and the second ON CONFLICT DO UPDATE silently reassigns the barcode to
	// a different item/variant — it then scans to the wrong product at the
	// till. The DSN's _txlock=immediate (ut-docs#311) makes this BeginTx run
	// BEGIN IMMEDIATE, taking the write lock at BEGIN — before the SELECT
	// checks — which is what closes the race (a deferred BEGIN would only
	// take the write lock at the first write statement, after both checks
	// have run). That DSN guarantee is why this can be the repo's standard
	// BeginTx idiom rather than the dedicated-connection raw BEGIN
	// IMMEDIATE dance this method used to hand-roll: sql.Tx's own
	// Rollback/Commit bookkeeping also handles a cancelled request ctx
	// without leaking a mid-transaction pooled connection, which the raw
	// statement approach had to guard against by hand.
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("add barcode: begin: %w", err)
	}
	// No-op after a successful Commit (sql.ErrTxDone).
	defer func() { _ = tx.Rollback() }()
	if err := addBarcodeInTx(ctx, tx, in); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("add barcode: commit: %w", err)
	}
	return nil
}

// addBarcodeInTx runs AddBarcode's check-then-insert inside the caller's
// transaction (IMMEDIATE by DSN, so the write lock is already held before
// the checks run — see AddBarcode). The WHERE guard on each DO UPDATE is
// defence-in-depth on top of that lock: even called outside this locking
// path, the upsert can only ever refresh a barcode that already belongs to
// the SAME target — never steal it from another owner.
func addBarcodeInTx(ctx context.Context, tx *sql.Tx, in catalogtypes.BarcodeInput) error {
	if in.VariantID != "" {
		if err := ensureBarcodeAvailable(ctx, tx, in.Barcode, "variant", in.VariantID); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT is_active FROM item_variants WHERE id = ?`, in.VariantID).Scan(&active); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("variant not found: %s", in.VariantID)
			}
			return err
		}
		if active == 0 {
			return fmt.Errorf("%w: %s", ErrVariantInactive, in.VariantID)
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO variant_barcodes (barcode, variant_id, barcode_type, is_primary)
VALUES (?, ?, ?, ?)
ON CONFLICT(barcode) DO UPDATE SET barcode_type=excluded.barcode_type, is_primary=excluded.is_primary
WHERE variant_barcodes.variant_id = excluded.variant_id
`, in.Barcode, in.VariantID, in.BarcodeType, boolToInt(in.IsPrimary))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return fmt.Errorf("barcode %q already assigned to a different variant", in.Barcode)
		}
		return nil
	}
	// item barcode
	if err := ensureBarcodeAvailable(ctx, tx, in.Barcode, "item", in.ItemID); err != nil {
		return err
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT is_active FROM items WHERE id = ?`, in.ItemID).Scan(&active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("item not found: %s", in.ItemID)
		}
		return err
	}
	if active == 0 {
		return fmt.Errorf("item %s inactive", in.ItemID)
	}
	res, err := tx.ExecContext(ctx, `
INSERT INTO item_barcodes (barcode, item_id, barcode_type, is_primary)
VALUES (?, ?, ?, ?)
ON CONFLICT(barcode) DO UPDATE SET barcode_type=excluded.barcode_type, is_primary=excluded.is_primary
WHERE item_barcodes.item_id = excluded.item_id
`, in.Barcode, in.ItemID, in.BarcodeType, boolToInt(in.IsPrimary))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("barcode %q already assigned to a different item", in.Barcode)
	}
	return nil
}

// validEAN13 delegates to the shared catimport/barcode checksum (ADR-0059
// Decision §1 — "reuse/extract ... rather than duplicating it") instead of
// keeping its own copy of the GS1 check-digit algorithm.
func validEAN13(code string) bool {
	return barcode.ValidEAN13Checksum(code)
}

func nullable(s *string) any {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullableIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullableInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ensureBarcodeAvailable enforces the (item_id XOR variant_id) rule across barcode tables.
// It permits re-inserting the same barcode for the same target, but blocks cross-target moves.
// It runs inside AddBarcode's transaction — IMMEDIATE by DSN
// (_txlock=immediate, ut-docs#311), so the write lock is held before this
// check runs and the check and the subsequent insert are atomic.
func ensureBarcodeAvailable(ctx context.Context, tx *sql.Tx, barcode, targetType, targetID string) error {
	var existing string
	switch targetType {
	case "item":
		if err := tx.QueryRowContext(ctx, `SELECT item_id FROM item_barcodes WHERE barcode = ?`, barcode).Scan(&existing); err == nil {
			if existing != targetID {
				return &BarcodeConflictError{TargetType: "item", TargetID: existing}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT variant_id FROM variant_barcodes WHERE barcode = ?`, barcode).Scan(&existing); err == nil {
			return &BarcodeConflictError{TargetType: "variant", TargetID: existing}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	case "variant":
		if err := tx.QueryRowContext(ctx, `SELECT variant_id FROM variant_barcodes WHERE barcode = ?`, barcode).Scan(&existing); err == nil {
			if existing != targetID {
				return &BarcodeConflictError{TargetType: "variant", TargetID: existing}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT item_id FROM item_barcodes WHERE barcode = ?`, barcode).Scan(&existing); err == nil {
			return &BarcodeConflictError{TargetType: "item", TargetID: existing}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	default:
		return errors.New("invalid targetType for barcode")
	}
	return nil
}

// ItemsBySKU returns the ids of the items whose SKU equals sku
// (case-insensitive; at most 3 are read, enough to see an ambiguity).
// variantOnly is true when no item matches but an item variant carries the
// SKU. Used by the photo bulk import (ut-docs#6527), which updates items
// only and refuses a variant or ambiguous SKU.
func (r *CatalogRepo) ItemsBySKU(ctx context.Context, sku string) (ids []string, variantOnly bool, err error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id FROM items WHERE sku = ? COLLATE NOCASE LIMIT 3`, sku)
	if err != nil {
		return nil, false, fmt.Errorf("items by sku: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, false, fmt.Errorf("items by sku: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("items by sku: %w", err)
	}
	if len(ids) > 0 {
		return ids, false, nil
	}
	var one int
	err = r.db.QueryRowContext(ctx,
		`SELECT 1 FROM item_variants WHERE sku = ? COLLATE NOCASE LIMIT 1`, sku).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("items by sku: %w", err)
	}
	return nil, true, nil
}
