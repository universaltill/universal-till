package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/catalogtypes"
	"github.com/universaltill/universal-till/internal/iconid"
)

// This file holds the repository write paths behind the manage-shop
// catalog directives (ut-docs reference/manage-shop-catalog-api.md §3):
// save_item, save_category and delete_category. Each is ONE transaction —
// BEGIN IMMEDIATE via the DSN's _txlock=immediate — so a directive applies
// all or nothing, and each is idempotent: applying the same patch twice
// leaves the same state (the cloud re-serves a directive whose result post
// was lost). Validation errors are plain, owner-readable English sentences
// naming the object: the cloud shows them verbatim inside a translated
// frame.

// Limits shared with the cloud's pre-queue validation (contract §2.11).
const (
	maxItemBarcodes       = 20
	maxBarcodeLen         = 64
	maxItemModifierGroups = 50
	// maxItemPriceMinor is the save_item price ceiling, the same bound as
	// a modifier option's price delta (maxOptionPriceDeltaMinor).
	maxItemPriceMinor = 999_999_999
	// MaxCategoryDepth is how many levels a category tree may have (a
	// top-level category is level 1). Contract §6 R2: one constant on each
	// side, the product owner can change it.
	MaxCategoryDepth = 3
)

// ItemPatch is a save_item directive: a nil field is absent (keep), a
// non-nil one is set. Barcodes, ModifierGroupIDs, ModifierOptOutIDs and
// Tags are FULL sets (an empty list clears).
type ItemPatch struct {
	ID         string
	Create     bool
	Name       *string
	PriceMinor *int64
	SKU        *string
	CategoryID *string
	Color      *string
	// Icon is the item's icon id (ut-docs#3584, items.icon): "" clears it.
	// One picture per item (SetItemPicture): a non-empty icon replaces the
	// item's thumbnail, the same rule as CategorySave.Icon.
	Icon           *string
	Barcodes       *[]string
	Active         *bool
	IsWeighed      *bool
	StockUntracked *bool
	// ItemType sets items.item_type (ut-docs#4214): "standard" or
	// "gift_voucher"; anything else is refused (ErrInvalidItemType).
	ItemType          *string
	ModifierGroupIDs  *[]string
	ModifierOptOutIDs *[]string
	// Tags is the item's FULL tag set as display labels (ut-docs#7870,
	// ADR-0246): nil keeps the stored tags, an empty list clears them. The
	// set goes through PrepareTags; a refused label or a set over the limit
	// refuses the patch with a *TagError.
	Tags *[]string
	// Allergens edits the item's allergen declaration (ut-docs#8365); nil
	// keeps it.
	Allergens *AllergenEdit
	// NetQuantityValue/NetQuantityUnit set a pre-packed item's net content
	// (ut-docs#3402, the set_net_quantity directive). They travel as a
	// pair: either non-nil means the patch sets BOTH, and the pair must
	// pass catalogtypes.ValidNetQuantity. Both nil = keep the stored pair.
	NetQuantityValue *int64
	NetQuantityUnit  *string
	// ClearNetQuantity removes the stored pair (both columns NULL). It is
	// its own flag because nil already means "keep"; combining it with
	// either net-quantity field is refused.
	ClearNetQuantity bool
	// The fields below are set only by the cloud catalogue pull (ADR-0162
	// §4, ut-docs#4463); no directive sends them. Description "" clears;
	// Unit "" is stored as "each" (updateItemExec's rule); TaxCodeID ""
	// clears the item's tax code, any other id must be an active tax code.
	// SellScreenRemoved true takes the item off the quick buttons for good
	// with RemoveFromSellScreen's statements (removed wins over hidden).
	Description       *string
	Unit              *string
	TaxCodeID         *string
	AgeRestricted     *bool
	SellScreenHidden  *bool
	SellScreenRemoved *bool
}

// ItemSaveResult reports what SaveItem did.
type ItemSaveResult struct {
	Created bool
	Name    string
	// Changed lists the patch's fields that were present, for the audit row.
	Changed []string
	// ClearedImagePath is the library tile a non-empty icon replaced, "" when
	// none was cleared. Never an uploaded photo since ut-docs#6028, which an
	// icon keeps; the caller's upload-file removal is defensive.
	ClearedImagePath string
	// AllergenConflict: the declaration had changed since the editor saw it,
	// so the item is now not declared (ut-docs#8365).
	AllergenConflict bool
}

// validBarcodeText reports whether code is 1–64 printable ASCII characters
// (0x21–0x7E), the contract's barcode rule.
func validBarcodeText(code string) bool {
	if code == "" || len(code) > maxBarcodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < 0x21 || code[i] > 0x7E {
			return false
		}
	}
	return true
}

type resolvedBarcode struct {
	raw, key, typ string
}

// resolveBarcodeSet checks a full barcode set (save_item's or
// save_item_variant's) and resolves each code to its stored key exactly as
// AddBarcode does (ADR-0059 §3). It runs outside the write transaction: it
// reads the shop's enabled symbologies, which these writes never change.
// owner ("an item", "a variant") words the size refusal.
func (r *CatalogRepo) resolveBarcodeSet(ctx context.Context, codes []string, owner string) ([]resolvedBarcode, error) {
	if len(codes) > maxItemBarcodes {
		return nil, fmt.Errorf("%s can have at most %d barcodes", owner, maxItemBarcodes)
	}
	out := make([]resolvedBarcode, 0, len(codes))
	seen := map[string]bool{}
	for _, raw := range codes {
		raw = strings.TrimSpace(raw)
		if !validBarcodeText(raw) {
			return nil, fmt.Errorf("barcode %q must be 1–%d printable characters with no spaces", raw, maxBarcodeLen)
		}
		dec, enabled, ok := r.matchBarcode(ctx, raw)
		if !ok {
			return nil, fmt.Errorf("%w: %q (enabled: %s)", ErrBarcodeNoSymbologyMatch, raw, strings.Join(enabled, ", "))
		}
		if seen[dec.LookupKey] {
			return nil, fmt.Errorf("barcode %s is listed twice", raw)
		}
		seen[dec.LookupKey] = true
		out = append(out, resolvedBarcode{raw: raw, key: dec.LookupKey, typ: strings.ToUpper(dec.SymbologyID)})
	}
	return out, nil
}

// SaveItem applies a save_item directive (contract §3.1) in one
// transaction: create-with-id or update, full barcode-set replace (the
// first barcode is the primary; variant barcodes are untouched),
// deactivate/reactivate, and the item's direct modifier-group links and
// opt-outs. A barcode used by another item or variant fails with a
// *BarcodeConflictError (wrapped with the barcode) so the caller can name
// the other item.
func (r *CatalogRepo) SaveItem(ctx context.Context, p ItemPatch) (ItemSaveResult, error) {
	var res ItemSaveResult
	p, barcodes, err := r.prepareItemPatch(ctx, p, true)
	if err != nil {
		return res, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("save item: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if res, err = r.saveItemTx(ctx, tx, p, barcodes); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("save item: commit: %w", err)
	}
	return res, nil
}

// SaveItemTx is SaveItem inside the caller's transaction — the cloud
// catalogue pull applies up to 100 rows per transaction (ADR-0162 §4,
// ut-docs#4463) through the same validation and write path. Barcodes are
// refused here: resolving them reads the shop's symbology settings through
// the pool, which must not run inside a held write transaction.
func (r *CatalogRepo) SaveItemTx(ctx context.Context, tx *sql.Tx, p ItemPatch) (ItemSaveResult, error) {
	if p.Barcodes != nil {
		return ItemSaveResult{}, errors.New("save item: barcodes cannot be saved inside a caller's transaction")
	}
	p, _, err := r.prepareItemPatch(ctx, p, false)
	if err != nil {
		return ItemSaveResult{}, err
	}
	prev, exists, err := getItemExec(ctx, tx, p.ID)
	if err != nil {
		return ItemSaveResult{}, err
	}
	res, err := r.saveItemTx(ctx, tx, p, nil)
	if err != nil || !exists {
		return res, err
	}
	if res.Name != prev.Name || (p.Description != nil && *p.Description != prev.Description) {
		err = clearStaleAllergensTx(ctx, tx, AllergenItem, p.ID)
	}
	return res, err
}

// prepareItemPatch is SaveItem's validation that needs no write
// transaction: it trims and checks every field, and (resolveBarcodes)
// resolves the barcode set through the pool. A malformed patch never takes
// the write lock.
func (r *CatalogRepo) prepareItemPatch(ctx context.Context, p ItemPatch, resolveBarcodes bool) (ItemPatch, []resolvedBarcode, error) {
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		return p, nil, errors.New("missing id")
	}
	// Validate everything that needs no database first, so a malformed
	// patch never takes the write lock.
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" {
			return p, nil, errors.New("the item name must not be blank")
		}
		p.Name = &n
	}
	if p.PriceMinor != nil && *p.PriceMinor < 0 {
		return p, nil, errors.New("the price must not be negative")
	}
	if p.PriceMinor != nil && *p.PriceMinor > maxItemPriceMinor {
		return p, nil, fmt.Errorf("the price must be at most %d in minor units", maxItemPriceMinor)
	}
	if p.SKU != nil {
		s := strings.TrimSpace(*p.SKU)
		p.SKU = &s
	}
	if p.Color != nil {
		c := strings.TrimSpace(*p.Color)
		if !catalogtypes.ValidItemColor(c) {
			return p, nil, fmt.Errorf("colour %q is not one of the palette colours", c)
		}
		p.Color = &c
	}
	if p.Icon != nil {
		ic := strings.TrimSpace(*p.Icon)
		if ic != "" && !iconid.ValidFormat(ic) {
			return p, nil, fmt.Errorf("icon %q is not a valid icon id", ic)
		}
		p.Icon = &ic
	}
	var barcodes []resolvedBarcode
	if p.Barcodes != nil {
		var err error
		if !resolveBarcodes {
			return p, nil, errors.New("save item: barcodes need resolving outside the transaction")
		}
		if barcodes, err = r.resolveBarcodeSet(ctx, *p.Barcodes, "an item"); err != nil {
			return p, nil, err
		}
	}
	for _, list := range []*[]string{p.ModifierGroupIDs, p.ModifierOptOutIDs} {
		if list != nil && len(*list) > maxItemModifierGroups {
			return p, nil, fmt.Errorf("an item can have at most %d modifier groups", maxItemModifierGroups)
		}
	}
	if p.Tags != nil {
		tags, err := PrepareTags(*p.Tags)
		if err != nil {
			return p, nil, err
		}
		p.Tags = &tags
	}
	setNetQuantity := p.NetQuantityValue != nil || p.NetQuantityUnit != nil
	if setNetQuantity && (p.ClearNetQuantity || !catalogtypes.ValidNetQuantity(p.NetQuantityValue, p.NetQuantityUnit)) {
		// updateItemExec checks the pair again; this fails fast, before
		// the write lock, like every other field here.
		return p, nil, ErrInvalidNetQuantity
	}
	if p.Description != nil {
		desc := strings.TrimSpace(*p.Description)
		p.Description = &desc
	}
	if p.Unit != nil {
		u := strings.TrimSpace(*p.Unit)
		p.Unit = &u
	}
	if p.TaxCodeID != nil {
		tc := strings.TrimSpace(*p.TaxCodeID)
		p.TaxCodeID = &tc
	}
	return p, barcodes, nil
}

// saveItemTx is SaveItem's write, in tx, of an already prepared patch.
func (r *CatalogRepo) saveItemTx(ctx context.Context, tx *sql.Tx, p ItemPatch, barcodes []resolvedBarcode) (ItemSaveResult, error) {
	var res ItemSaveResult
	setNetQuantity := p.NetQuantityValue != nil || p.NetQuantityUnit != nil
	cur, exists, err := getItemExec(ctx, tx, p.ID)
	if err != nil {
		return res, err
	}
	if exists && p.Allergens != nil {
		// The person saw the value as it was before this save, which may
		// rename the item and so clear it (migration 177).
		e := *p.Allergens
		if e.base, _, err = getAllergens(ctx, tx, AllergenItem, p.ID); err != nil {
			return res, err
		}
		e.hasBase, p.Allergens = true, &e
	}
	if !exists {
		if !p.Create {
			return res, ErrItemNotFound
		}
		if p.Name == nil {
			return res, errors.New("a new item needs a name")
		}
		if p.PriceMinor == nil {
			return res, errors.New("a new item needs a price")
		}
		in := catalogtypes.ItemInput{ID: p.ID, Name: *p.Name, BasePrice: *p.PriceMinor, IsActive: true}
		if p.SKU != nil {
			in.SKU = *p.SKU
		}
		if p.StockUntracked != nil {
			// Decided at insert time: CreateItemTx skips the inventory
			// placeholder row for an untracked item (ut-docs#1850).
			in.StockUntracked = *p.StockUntracked
		}
		if p.ItemType != nil {
			in.ItemType = *p.ItemType
		}
		if p.CategoryID != nil {
			// Steers the generated SKU's shape (ut-docs#3087). Validated
			// here, before the INSERT, so an unknown id gets the same
			// message as the update path below rather than a raw FK error.
			if cat := strings.TrimSpace(*p.CategoryID); cat != "" {
				if ok, err := rowExists(ctx, tx, `SELECT 1 FROM categories WHERE id = ? AND is_active = 1`, cat); err != nil {
					return res, fmt.Errorf("save item: check category: %w", err)
				} else if !ok {
					return res, fmt.Errorf("category %s does not exist on this till or is deleted", cat)
				}
				in.CategoryID = &cat
			}
		}
		// A blank SKU is generated by CreateItemTx (ut-docs#1459, #3087).
		_, err = r.CreateItemTx(ctx, tx, in)
		if errors.Is(err, ErrSKUExists) {
			return res, r.skuTakenError(ctx, tx, in.SKU, p.ID)
		}
		if err != nil {
			return res, err
		}
		cur, _, err = getItemExec(ctx, tx, p.ID)
		if err != nil {
			return res, err
		}
		res.Created = true
		p.SKU = nil // already written
	} else if p.SKU != nil && *p.SKU == "" {
		if p.Create {
			// A re-served create (its result post was lost): blank means
			// "generate one" on create, and the item already has its SKU,
			// so the field reads as absent (contract §3.1).
			p.SKU = nil
		} else {
			return res, errors.New("the sku must not be blank")
		}
	}

	// Scalar fields, then one row write through the same updateItemExec
	// the local item editor uses.
	oldPrice, priceKnown, _ := resolveCurrentPriceExec(ctx, tx, p.ID, "")
	if p.Name != nil {
		n, err := checkReceivedName(&cur.Name, *p.Name)
		if err != nil {
			return res, err
		}
		cur.Name = n
		res.Changed = append(res.Changed, "name")
	}
	if p.PriceMinor != nil {
		cur.BasePrice = *p.PriceMinor
		res.Changed = append(res.Changed, "price_minor")
	}
	if p.SKU != nil {
		cur.SKU = *p.SKU
		res.Changed = append(res.Changed, "sku")
	}
	if p.CategoryID != nil {
		cat := strings.TrimSpace(*p.CategoryID)
		if cat == "" {
			cur.CategoryID = nil
		} else {
			if ok, err := rowExists(ctx, tx, `SELECT 1 FROM categories WHERE id = ? AND is_active = 1`, cat); err != nil {
				return res, fmt.Errorf("save item: check category: %w", err)
			} else if !ok {
				return res, fmt.Errorf("category %s does not exist on this till or is deleted", cat)
			}
			cur.CategoryID = &cat
		}
		res.Changed = append(res.Changed, "category_id")
	}
	if p.Color != nil {
		cur.Color = *p.Color
		res.Changed = append(res.Changed, "color")
	}
	if p.IsWeighed != nil {
		cur.IsWeighed = *p.IsWeighed
		res.Changed = append(res.Changed, "is_weighed")
	}
	if p.StockUntracked != nil {
		cur.StockUntracked = *p.StockUntracked
		res.Changed = append(res.Changed, "stock_untracked")
	}
	if p.ItemType != nil {
		cur.ItemType = *p.ItemType
		res.Changed = append(res.Changed, "item_type")
	}
	if setNetQuantity {
		// The pair travels together: a patch carrying it replaces both.
		cur.NetQuantityValue = p.NetQuantityValue
		cur.NetQuantityUnit = p.NetQuantityUnit
		res.Changed = append(res.Changed, "net_quantity")
	} else if p.ClearNetQuantity {
		cur.NetQuantityValue = nil
		cur.NetQuantityUnit = nil
		res.Changed = append(res.Changed, "net_quantity")
	}
	if p.Description != nil {
		cur.Description = *p.Description
		res.Changed = append(res.Changed, "description")
	}
	if p.Unit != nil {
		cur.Unit = *p.Unit
		res.Changed = append(res.Changed, "unit")
	}
	if p.TaxCodeID != nil {
		if tc := *p.TaxCodeID; tc == "" {
			cur.TaxCodeID = nil
		} else {
			if ok, err := rowExists(ctx, tx, `SELECT 1 FROM tax_codes WHERE id = ? AND is_active = 1`, tc); err != nil {
				return res, fmt.Errorf("save item: check tax code: %w", err)
			} else if !ok {
				return res, fmt.Errorf("tax code %s does not exist on this till or is inactive", tc)
			}
			cur.TaxCodeID = &tc
		}
		res.Changed = append(res.Changed, "tax_code_id")
	}
	if p.AgeRestricted != nil {
		cur.AgeRestricted = *p.AgeRestricted
		res.Changed = append(res.Changed, "age_restricted")
	}
	wasActive := cur.IsActive
	if p.Active != nil {
		cur.IsActive = *p.Active
		res.Changed = append(res.Changed, "active")
	}
	if err := updateItemExec(ctx, tx, cur); err != nil {
		if errors.Is(err, ErrSKUExists) {
			return res, r.skuTakenError(ctx, tx, cur.SKU, p.ID)
		}
		return res, err
	}
	if priceKnown && !res.Created {
		if err := recordPriceChangeExec(ctx, tx, p.ID, "", oldPrice, cur.BasePrice, time.Now()); err != nil {
			return res, fmt.Errorf("save item: record price change: %w", err)
		}
	}
	// The same cascade DeactivateItem applies (ut-docs#4348): switching the
	// item off retires its live variants, switching it back on revives
	// exactly those. A just-created item has no variants, so this is a
	// no-op there.
	if !res.Created {
		if err := cascadeItemActiveToVariants(ctx, tx, p.ID, wasActive, cur.IsActive); err != nil {
			return res, fmt.Errorf("save item: %w", err)
		}
	}

	if err := saveItemSellScreenTx(ctx, tx, p, &res); err != nil {
		return res, err
	}
	if p.Icon != nil {
		if err := saveItemIconTx(ctx, tx, p.ID, *p.Icon, &res); err != nil {
			return res, err
		}
		res.Changed = append(res.Changed, "icon")
	}
	if p.Barcodes != nil {
		if err := replaceItemBarcodesTx(ctx, tx, p.ID, barcodes); err != nil {
			return res, err
		}
		res.Changed = append(res.Changed, "barcodes")
	}
	if p.ModifierGroupIDs != nil {
		ids := dedupeIDs(*p.ModifierGroupIDs)
		if err := requireGroupsTx(ctx, tx, ids); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM item_modifier_group_links WHERE item_id = ?`, p.ID); err != nil {
			return res, fmt.Errorf("save item: clear group links: %w", err)
		}
		for i, gid := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO item_modifier_group_links (item_id, group_id, sort_order) VALUES (?, ?, ?)`, p.ID, gid, i); err != nil {
				return res, fmt.Errorf("save item: link group: %w", err)
			}
		}
		res.Changed = append(res.Changed, "modifier_group_ids")
	}
	if p.ModifierOptOutIDs != nil {
		ids := dedupeIDs(*p.ModifierOptOutIDs)
		if err := requireGroupsTx(ctx, tx, ids); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM item_modifier_group_opt_outs WHERE item_id = ?`, p.ID); err != nil {
			return res, fmt.Errorf("save item: clear opt-outs: %w", err)
		}
		for _, gid := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO item_modifier_group_opt_outs (item_id, group_id) VALUES (?, ?)`, p.ID, gid); err != nil {
				return res, fmt.Errorf("save item: opt out: %w", err)
			}
		}
		res.Changed = append(res.Changed, "modifier_opt_out_ids")
	}
	if p.Tags != nil {
		if _, err := r.SetItemTagsTx(ctx, tx, p.ID, *p.Tags, TagWriteLocal); err != nil {
			return res, err
		}
		res.Changed = append(res.Changed, "tags")
	}
	if p.Allergens != nil {
		if res.Created {
			p.Allergens = &AllergenEdit{Next: p.Allergens.Next} // nothing here to conflict with
		}
		if res.AllergenConflict, err = editAllergensTx(ctx, tx, AllergenItem, p.ID, *p.Allergens); err != nil {
			return res, err
		}
		res.Changed = append(res.Changed, "allergens")
	}
	res.Name = cur.Name
	return res, nil
}

// saveItemSellScreenTx applies the patch's sell-screen flags. Removed
// wins, exactly as RemoveFromSellScreen: removing clears hidden and deletes
// the item's explicit quick-button row. Clearing removed only lifts the
// flag (the item can be added back as a quick button); it never invents a
// button.
func saveItemSellScreenTx(ctx context.Context, tx *sql.Tx, p ItemPatch, res *ItemSaveResult) error {
	removed := p.SellScreenRemoved != nil && *p.SellScreenRemoved
	if p.SellScreenHidden != nil && !removed {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET sell_screen_hidden = ?, updated_at = datetime('now') WHERE id = ?`, boolToInt(*p.SellScreenHidden), p.ID); err != nil {
			return fmt.Errorf("save item: sell screen hidden: %w", err)
		}
		res.Changed = append(res.Changed, "sell_screen_hidden")
	}
	if p.SellScreenRemoved == nil {
		return nil
	}
	if removed {
		if _, err := tx.ExecContext(ctx, `UPDATE items SET sell_screen_removed = 1, sell_screen_hidden = 0, updated_at = datetime('now') WHERE id = ?`, p.ID); err != nil {
			return fmt.Errorf("save item: remove from sell screen: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM shortcut_buttons WHERE item_id = ?`, p.ID); err != nil {
			return fmt.Errorf("save item: remove from sell screen: clear shortcut rows: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE items SET sell_screen_removed = 0, updated_at = datetime('now') WHERE id = ?`, p.ID); err != nil {
		return fmt.Errorf("save item: sell screen removed: %w", err)
	}
	res.Changed = append(res.Changed, "sell_screen_removed")
	return nil
}

// saveItemIconTx applies save_item's icon (ut-docs#3584) with the rule
// SaveCategory applies to a category's (ut-docs#3585, ut-docs#6028): an
// uploaded photo is kept — it shows, and the icon is its fallback once the
// photo is removed — while a library tile (named or the generic one) is
// dropped, since the icon replaces it. A cleared icon ("") leaves a photo
// alone, but a library tile in the thumbnail row IS the item's icon (it
// renders and is reported as its id), so clearing the icon clears that tile
// too.
func saveItemIconTx(ctx context.Context, tx *sql.Tx, itemID, icon string, res *ItemSaveResult) error {
	var thumb string
	err := tx.QueryRowContext(ctx, `SELECT path FROM item_images WHERE item_id = ? AND role = 'thumbnail' LIMIT 1`, itemID).Scan(&thumb)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("save item: read thumbnail: %w", err)
	}
	keep := thumb
	if icon != "" {
		// iconid.Resolve draws a set icon over a library tile, so the tile
		// is redundant; an uploaded photo wins and is kept.
		if path, _ := iconid.Resolve(thumb, icon); path == "" && thumb != "" {
			keep = ""
			res.ClearedImagePath = thumb // a tile has no file to remove
		}
	} else if iconid.IDForAssetPath(thumb) != "" {
		keep = ""
	}
	if thumb != "" && keep == thumb {
		// The thumbnail stays: write only the icon column, leaving the
		// thumbnail row (and the sell-screen generation it drives) alone.
		if _, err := tx.ExecContext(ctx, `UPDATE items SET icon = ? WHERE id = ?`, nullableString(icon), itemID); err != nil {
			return fmt.Errorf("save item: icon: %w", err)
		}
		return nil
	}
	return setItemPictureExec(ctx, tx, itemID, keep, icon)
}

// skuTakenError names the item that already holds sku.
func (r *CatalogRepo) skuTakenError(ctx context.Context, tx *sql.Tx, sku, selfID string) error {
	var owner string
	if err := tx.QueryRowContext(ctx, `SELECT name FROM items WHERE sku = ? AND id <> ?`, sku, selfID).Scan(&owner); err == nil {
		return fmt.Errorf("SKU %s is already used by %s: %w", sku, owner, ErrSKUExists)
	}
	return fmt.Errorf("SKU %s is already used by another item: %w", sku, ErrSKUExists)
}

// requireGroupsTx fails unless every id names an existing modifier group
// (active or not: a direct link to a deactivated group is kept, never
// silently dropped by a full-set save).
func requireGroupsTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	for _, gid := range ids {
		if ok, err := rowExists(ctx, tx, `SELECT 1 FROM item_modifier_groups WHERE id = ?`, gid); err != nil {
			return fmt.Errorf("check modifier group: %w", err)
		} else if !ok {
			return fmt.Errorf("%w: %s", ErrModifierGroupNotFound, gid)
		}
	}
	return nil
}

// replaceItemBarcodesTx makes want (already resolved to stored keys) the
// item's full item-level barcode set, want[0] primary: barcodes no longer
// listed are deleted, the rest upserted. Availability is checked with the
// same ensureBarcodeAvailable AddBarcode uses, but WITHOUT AddBarcode's
// active-item check — an inactive item's barcodes are editable too (the
// Inactive filter's inspector).
func replaceItemBarcodesTx(ctx context.Context, tx *sql.Tx, itemID string, want []resolvedBarcode) error {
	keep := make(map[string]bool, len(want))
	for _, b := range want {
		keep[b.key] = true
		if err := ensureBarcodeAvailable(ctx, tx, b.key, "item", itemID); err != nil {
			var conflict *BarcodeConflictError
			if errors.As(err, &conflict) {
				conflict.Barcode = b.raw
			}
			return fmt.Errorf("barcode %s: %w", b.raw, err)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT barcode FROM item_barcodes WHERE item_id = ?`, itemID)
	if err != nil {
		return fmt.Errorf("save item: read barcodes: %w", err)
	}
	var drop []string
	for rows.Next() {
		var bc string
		if err := rows.Scan(&bc); err != nil {
			rows.Close()
			return fmt.Errorf("save item: read barcodes: %w", err)
		}
		if !keep[bc] {
			drop = append(drop, bc)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("save item: read barcodes: %w", err)
	}
	for _, bc := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM item_barcodes WHERE barcode = ? AND item_id = ?`, bc, itemID); err != nil {
			return fmt.Errorf("save item: delete barcode: %w", err)
		}
	}
	for i, b := range want {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO item_barcodes (barcode, item_id, barcode_type, is_primary)
VALUES (?, ?, ?, ?)
ON CONFLICT(barcode) DO UPDATE SET barcode_type = excluded.barcode_type, is_primary = excluded.is_primary
WHERE item_barcodes.item_id = excluded.item_id`, b.key, itemID, b.typ, boolToInt(i == 0)); err != nil {
			return fmt.Errorf("save item: write barcode %s: %w", b.raw, err)
		}
	}
	return nil
}

// CategorySave is a save_category directive (contract §3.2): nil = keep.
type CategorySave struct {
	ID               string
	Create           bool
	Name             *string
	ParentID         *string
	Color            *string
	Icon             *string
	ShowOnSaleScreen *bool
	GroupIDs         *[]string
	StationIDs       *[]string
	// SortOrder sets categories.sort_order as given (the cloud catalogue
	// pull, ADR-0162 §4, ut-docs#4463: the cloud masters the order). No
	// directive sends it — set_category_order renumbers the whole list.
	SortOrder *int
}

// CategorySaveResult reports what SaveCategory did.
type CategorySaveResult struct {
	Created bool
	Name    string
	Changed []string
}

type catNode struct {
	parent string
	active bool
}

// loadCategoryTreeTx reads every category's parent and active flag.
func loadCategoryTreeTx(ctx context.Context, tx *sql.Tx) (map[string]catNode, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(parent_id, ''), is_active FROM categories`)
	if err != nil {
		return nil, fmt.Errorf("category tree: %w", err)
	}
	defer rows.Close()
	out := map[string]catNode{}
	for rows.Next() {
		var id string
		var n catNode
		if err := rows.Scan(&id, &n.parent, &n.active); err != nil {
			return nil, fmt.Errorf("category tree: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// isDescendant reports whether candidate sits below id (walking
// candidate's parents up; a seen-set bounds a malformed cycle).
func isDescendant(tree map[string]catNode, id, candidate string) bool {
	seen := map[string]bool{}
	for cur := tree[candidate].parent; cur != "" && !seen[cur]; cur = tree[cur].parent {
		if cur == id {
			return true
		}
		seen[cur] = true
	}
	return false
}

// levelOf is id's level (1 = top level), counting parents up.
func levelOf(tree map[string]catNode, id string) int {
	level := 1
	seen := map[string]bool{id: true}
	for cur := tree[id].parent; cur != "" && !seen[cur]; cur = tree[cur].parent {
		seen[cur] = true
		level++
	}
	return level
}

// subtreeHeight is how many levels hang below id among ACTIVE categories
// (0 = no active children).
func subtreeHeight(tree map[string]catNode, id string) int {
	children := map[string][]string{}
	for cid, n := range tree {
		if n.active && n.parent != "" {
			children[n.parent] = append(children[n.parent], cid)
		}
	}
	var walk func(string, map[string]bool) int
	walk = func(n string, seen map[string]bool) int {
		best := 0
		for _, c := range children[n] {
			if seen[c] {
				continue
			}
			seen[c] = true
			if h := 1 + walk(c, seen); h > best {
				best = h
			}
		}
		return best
	}
	return walk(id, map[string]bool{id: true})
}

// prepareCategorySave trims and checks a category save before any write.
func prepareCategorySave(p CategorySave) (CategorySave, error) {
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		return p, errors.New("missing id")
	}
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" {
			return p, ErrCategoryNameRequired
		}
		p.Name = &n
	}
	if p.Color != nil {
		c := strings.TrimSpace(*p.Color)
		if !catalogtypes.ValidItemColor(c) {
			return p, fmt.Errorf("colour %q is not one of the palette colours", c)
		}
		p.Color = &c
	}
	if p.Icon != nil {
		ic := strings.TrimSpace(*p.Icon)
		if ic != "" && !iconid.ValidFormat(ic) {
			return p, fmt.Errorf("icon %q is not a valid icon id", ic)
		}
		p.Icon = &ic
	}
	if p.ParentID != nil {
		pid := strings.TrimSpace(*p.ParentID)
		p.ParentID = &pid
	}
	if p.SortOrder != nil && *p.SortOrder < 0 {
		return p, errors.New("the sort order must not be negative")
	}
	return p, nil
}

// SaveCategory applies a save_category directive (contract §3.2) in one
// transaction: create-with-id or update, a parent move (the new parent must
// exist and be active, must not be the category itself or below it, and
// the whole moved subtree must stay within MaxCategoryDepth levels), the
// icon id (format only — the sale screen renders only ids the till's
// registry knows), the show-on-sale-screen flag, and the modifier-group and
// kitchen-station link sets.
func (r *CatalogRepo) SaveCategory(ctx context.Context, p CategorySave) (CategorySaveResult, error) {
	var res CategorySaveResult
	p, err := prepareCategorySave(p)
	if err != nil {
		return res, err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("save category: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if res, err = saveCategoryTx(ctx, tx, p); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("save category: commit: %w", err)
	}
	return res, nil
}

// SaveCategoryTx is SaveCategory inside the caller's transaction (the
// cloud catalogue pull's ≤100-row chunks, ADR-0162 §4, ut-docs#4463):
// the same validation and write.
func (r *CatalogRepo) SaveCategoryTx(ctx context.Context, tx *sql.Tx, p CategorySave) (CategorySaveResult, error) {
	p, err := prepareCategorySave(p)
	if err != nil {
		return CategorySaveResult{}, err
	}
	return saveCategoryTx(ctx, tx, p)
}

// saveCategoryTx is SaveCategory's write, in tx, of a prepared save.
func saveCategoryTx(ctx context.Context, tx *sql.Tx, p CategorySave) (CategorySaveResult, error) {
	var res CategorySaveResult
	var name, parent, color, icon, imagePath string
	var hidden, active bool
	err := tx.QueryRowContext(ctx, `
SELECT name, COALESCE(parent_id, ''), COALESCE(color, ''), COALESCE(icon, ''), COALESCE(image_path, ''), sell_screen_hidden, is_active
FROM categories WHERE id = ?`, p.ID).Scan(&name, &parent, &color, &icon, &imagePath, &hidden, &active)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if !p.Create {
			return res, ErrCategoryNotFound
		}
		if p.Name == nil {
			return res, errors.New("a new category needs a name")
		}
		n, err := checkReceivedName(nil, *p.Name)
		if err != nil {
			return res, err
		}
		p.Name = &n
		var maxOrder sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MAX(sort_order) FROM categories`).Scan(&maxOrder); err != nil {
			return res, fmt.Errorf("save category: sort order: %w", err)
		}
		sortOrder := 0
		if maxOrder.Valid {
			sortOrder = int(maxOrder.Int64) + 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO categories (id, name, sort_order, is_active) VALUES (?, ?, ?, 1)`, p.ID, *p.Name, sortOrder); err != nil {
			return res, fmt.Errorf("save category: insert: %w", err)
		}
		name, active, res.Created = *p.Name, true, true
	case err != nil:
		return res, fmt.Errorf("save category: load: %w", err)
	}

	if p.Name != nil {
		if !res.Created {
			n, err := checkReceivedName(&name, *p.Name)
			if err != nil {
				return res, err
			}
			p.Name = &n
		}
		if active {
			var other string
			err := tx.QueryRowContext(ctx, `SELECT name FROM categories WHERE is_active = 1 AND id <> ? AND lower(name) = lower(?) LIMIT 1`, p.ID, *p.Name).Scan(&other)
			if err == nil {
				return res, fmt.Errorf("a category named %s already exists", *p.Name)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return res, fmt.Errorf("save category: name check: %w", err)
			}
		}
		name = *p.Name
		res.Changed = append(res.Changed, "name")
	}
	if p.ParentID != nil {
		newParent := *p.ParentID
		if newParent != "" {
			tree, err := loadCategoryTreeTx(ctx, tx)
			if err != nil {
				return res, err
			}
			pn, ok := tree[newParent]
			if !ok || !pn.active {
				return res, fmt.Errorf("parent category %s does not exist on this till or is deleted", newParent)
			}
			if newParent == p.ID || isDescendant(tree, p.ID, newParent) {
				return res, fmt.Errorf("a category cannot be moved inside itself")
			}
			if levelOf(tree, newParent)+1+subtreeHeight(tree, p.ID) > MaxCategoryDepth {
				return res, fmt.Errorf("categories cannot be nested deeper than %d levels", MaxCategoryDepth)
			}
		}
		parent = newParent
		res.Changed = append(res.Changed, "parent_id")
	}
	if p.Color != nil {
		color = *p.Color
		res.Changed = append(res.Changed, "color")
	}
	if p.Icon != nil {
		icon = *p.Icon
		res.Changed = append(res.Changed, "icon")
		// A legacy library tile in image_path IS the category's old icon
		// (ut-docs#2717): a new icon replaces it (iconid.Resolve already
		// draws the icon over a tile), and clearing the icon clears a tile
		// that has an id too (#2717 review). An uploaded photo is kept
		// either way (ut-docs#3585): a category may have a photo and an
		// icon, the photo shown and the icon its fallback.
		if icon != "" {
			if path, _ := iconid.Resolve(imagePath, icon); path == "" {
				imagePath = ""
			}
		} else if iconid.IDForAssetPath(imagePath) != "" {
			imagePath = ""
		}
	}
	if p.ShowOnSaleScreen != nil {
		hidden = !*p.ShowOnSaleScreen
		res.Changed = append(res.Changed, "show_on_sale_screen")
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE categories SET name = ?, parent_id = ?, color = ?, icon = ?, image_path = ?, sell_screen_hidden = ?, updated_at = datetime('now') WHERE id = ?`,
		name, nullableString(parent), nullableString(color), nullableString(icon), nullableString(imagePath), boolToInt(hidden), p.ID); err != nil {
		return res, fmt.Errorf("save category: row: %w", err)
	}
	if _, _, err := writeCategoryLinksTx(ctx, tx, p.ID, p.GroupIDs, p.StationIDs); err != nil {
		return res, err
	}
	if p.GroupIDs != nil {
		res.Changed = append(res.Changed, "modifier_group_ids")
	}
	if p.StationIDs != nil {
		res.Changed = append(res.Changed, "station_ids")
	}
	if p.SortOrder != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE categories SET sort_order = ?, updated_at = datetime('now') WHERE id = ?`, *p.SortOrder, p.ID); err != nil {
			return res, fmt.Errorf("save category: sort order: %w", err)
		}
		res.Changed = append(res.Changed, "sort_order")
	}
	res.Name = name
	return res, nil
}

// CategoryDeleteResult reports what DeleteCategoryMoving did.
type CategoryDeleteResult struct {
	Name           string
	AlreadyDeleted bool
	MovedItems     int
	MovedChildren  int
}

// DeleteCategoryMoving applies a delete_category directive (contract §3.3)
// in one transaction: its subcategories move up to its own parent, every
// item in it (active and inactive) moves to moveItemsTo ("" =
// uncategorised), its modifier-group links and kitchen-station routes are
// deleted, and it is soft-deleted (is_active = 0) so past sales and
// reports keep its name. A target that is missing, deleted, the category
// itself or one of its subcategories fails the whole delete. An already
// deleted category reports AlreadyDeleted and changes nothing.
func (r *CatalogRepo) DeleteCategoryMoving(ctx context.Context, id, moveItemsTo string) (CategoryDeleteResult, error) {
	var res CategoryDeleteResult
	id, moveItemsTo = strings.TrimSpace(id), strings.TrimSpace(moveItemsTo)
	if id == "" {
		return res, errors.New("missing id")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("delete category: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if res, err = deleteCategoryMovingTx(ctx, tx, id, moveItemsTo); err != nil || res.AlreadyDeleted {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("delete category: commit: %w", err)
	}
	return res, nil
}

// DeleteCategoryMovingTx is DeleteCategoryMoving inside the caller's
// transaction (the cloud catalogue pull's tombstone rule, ADR-0162 §4,
// ut-docs#4463).
func (r *CatalogRepo) DeleteCategoryMovingTx(ctx context.Context, tx *sql.Tx, id, moveItemsTo string) (CategoryDeleteResult, error) {
	id, moveItemsTo = strings.TrimSpace(id), strings.TrimSpace(moveItemsTo)
	if id == "" {
		return CategoryDeleteResult{}, errors.New("missing id")
	}
	return deleteCategoryMovingTx(ctx, tx, id, moveItemsTo)
}

func deleteCategoryMovingTx(ctx context.Context, tx *sql.Tx, id, moveItemsTo string) (CategoryDeleteResult, error) {
	var res CategoryDeleteResult
	var parent string
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT name, COALESCE(parent_id, ''), is_active FROM categories WHERE id = ?`, id).Scan(&res.Name, &parent, &active); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return res, ErrCategoryNotFound
		}
		return res, fmt.Errorf("delete category: load: %w", err)
	}
	if !active {
		res.AlreadyDeleted = true
		return res, nil
	}
	if moveItemsTo != "" {
		tree, err := loadCategoryTreeTx(ctx, tx)
		if err != nil {
			return res, err
		}
		t, ok := tree[moveItemsTo]
		switch {
		case !ok || !t.active:
			return res, fmt.Errorf("category %s to move the items to does not exist on this till or is deleted", moveItemsTo)
		case moveItemsTo == id || isDescendant(tree, id, moveItemsTo):
			return res, fmt.Errorf("the items cannot move to the category being deleted or one of its subcategories")
		}
	}
	out, err := tx.ExecContext(ctx, `UPDATE categories SET parent_id = ?, updated_at = datetime('now') WHERE parent_id = ?`, nullableString(parent), id)
	if err != nil {
		return res, fmt.Errorf("delete category: re-parent: %w", err)
	}
	n, _ := out.RowsAffected()
	res.MovedChildren = int(n)
	out, err = tx.ExecContext(ctx, `UPDATE items SET category_id = ?, updated_at = datetime('now') WHERE category_id = ?`, nullableString(moveItemsTo), id)
	if err != nil {
		return res, fmt.Errorf("delete category: move items: %w", err)
	}
	n, _ = out.RowsAffected()
	res.MovedItems = int(n)
	for _, q := range []string{
		`DELETE FROM category_modifier_group_links WHERE category_id = ?`,
		`DELETE FROM category_station_routes WHERE category_id = ?`,
		`UPDATE categories SET is_active = 0, updated_at = datetime('now') WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return res, fmt.Errorf("delete category: %w", err)
		}
	}
	return res, nil
}

// runeLen is utf8.RuneCountInString, named for the save validations.
func runeLen(s string) int { return utf8.RuneCountInString(s) }
