package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Bounds for save_modifier_group (contract §2.11 / §3.4), the same the
// local admin creator and upsert_modifier_group use — but invalid values
// are REJECTED here, never coerced.
const (
	MaxModifierSelect        = 50
	maxGroupOptions          = 50
	maxOptionNameRunes       = 128
	maxOptionPriceDeltaMinor = 999_999_999
	maxGroupAttachIDs        = 200
)

// ModifierGroupSave is a save_modifier_group directive (contract §3.4):
// nil = keep. Options, when non-nil, is the FULL ordered set (an option
// left out is deleted; sort_order = index). The attach/detach lists are
// deltas.
type ModifierGroupSave struct {
	ID        string
	Create    bool
	Name      *string
	Required  *bool
	MinSelect *int
	MaxSelect *int
	Options   *[]ModifierOption
	// OptionTaxCodes sets options' tax codes by option id, "" = none. An
	// option not named here keeps its code, whatever Options says: a sender
	// that does not know the field must not lose it.
	OptionTaxCodes    map[string]string
	AttachCategoryIDs []string
	DetachCategoryIDs []string
	AttachItemIDs     []string
	DetachItemIDs     []string
	// The fields below are set only by the cloud catalogue pull (ADR-0162
	// §4, ut-docs#4491); no directive sends them. SortOrder sets the group
	// row's own sort_order (a legacy column no read path orders by — the
	// link rows carry each item's/category's order — kept so the cloud's
	// value round-trips); it must not be negative, as a category's. Active
	// sets is_active (UpdateGroup's flag); turning a group on checks its
	// name against the other active groups, as a rename does.
	SortOrder *int
	Active    *bool
	// clearRenamedAllergens (SaveGroupTx, the pull): an option that gets
	// another name loses its allergen declaration (clearStaleAllergensTx).
	clearRenamedAllergens bool
}

// ModifierGroupSaveResult reports what SaveGroup did.
type ModifierGroupSaveResult struct {
	Created bool
	Name    string
	Changed []string
}

// SaveGroup applies a save_modifier_group directive in one transaction:
// create-with-id or update of the group's name and selection rules, the
// options' full ordered set (known ids updated, unknown ids created with
// that id, unlisted ones deleted — sale_line_modifiers has no FK onto
// options, so past sales keep theirs), and category/item attach/detach.
// Idempotent: re-applying the same patch leaves the same state.
func (r *ModifierRepo) SaveGroup(ctx context.Context, p ModifierGroupSave) (ModifierGroupSaveResult, error) {
	var res ModifierGroupSaveResult
	p, err := prepareGroupSave(p)
	if err != nil {
		return res, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("save modifier group: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if res, err = saveGroupTx(ctx, tx, p); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("save modifier group: commit: %w", err)
	}
	return res, nil
}

// SaveGroupTx is SaveGroup inside the caller's transaction — the cloud
// catalogue pull's ≤100-row chunks (ADR-0162 §4, ut-docs#4491): the same
// validation and write.
func (r *ModifierRepo) SaveGroupTx(ctx context.Context, tx *sql.Tx, p ModifierGroupSave) (ModifierGroupSaveResult, error) {
	p, err := prepareGroupSave(p)
	if err != nil {
		return ModifierGroupSaveResult{}, err
	}
	p.clearRenamedAllergens = true
	return saveGroupTx(ctx, tx, p)
}

// prepareGroupSave is SaveGroup's validation that needs no database: a
// malformed patch never takes the write lock.
func prepareGroupSave(p ModifierGroupSave) (ModifierGroupSave, error) {
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		return p, errors.New("missing id")
	}
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" {
			return p, errors.New("the modifier group name must not be blank")
		}
		p.Name = &n
	}
	if p.SortOrder != nil && *p.SortOrder < 0 {
		return p, errors.New("the sort order must not be negative")
	}
	if p.Options != nil {
		if err := validateOptions(*p.Options); err != nil {
			return p, err
		}
	}
	for _, pair := range [][2][]string{{p.AttachCategoryIDs, p.DetachCategoryIDs}, {p.AttachItemIDs, p.DetachItemIDs}} {
		if len(pair[0]) > maxGroupAttachIDs || len(pair[1]) > maxGroupAttachIDs {
			return p, fmt.Errorf("at most %d ids per attach or detach list", maxGroupAttachIDs)
		}
		detach := map[string]bool{}
		for _, id := range pair[1] {
			detach[strings.TrimSpace(id)] = true
		}
		for _, id := range pair[0] {
			if detach[strings.TrimSpace(id)] {
				return p, fmt.Errorf("%s is both attached and detached", strings.TrimSpace(id))
			}
		}
	}
	return p, nil
}

// saveGroupTx is SaveGroup's write, in tx, of a prepared patch.
func saveGroupTx(ctx context.Context, tx *sql.Tx, p ModifierGroupSave) (ModifierGroupSaveResult, error) {
	var res ModifierGroupSaveResult
	var name string
	var required, active bool
	var minSel, maxSel int
	err := tx.QueryRowContext(ctx, `SELECT name, required, min_select, max_select, is_active FROM item_modifier_groups WHERE id = ?`, p.ID).
		Scan(&name, &required, &minSel, &maxSel, &active)
	exists, storedName := true, name
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if !p.Create {
			return res, ErrModifierGroupNotFound
		}
		if p.Name == nil {
			return res, errors.New("a new modifier group needs a name")
		}
		exists, active, minSel, maxSel = false, true, 0, 1
	case err != nil:
		return res, fmt.Errorf("save modifier group: load: %w", err)
	}
	if p.Active != nil {
		active = *p.Active
		res.Changed = append(res.Changed, "active")
	}
	if p.Name != nil {
		var stored *string
		if exists {
			s := name
			stored = &s
		}
		n, err := checkReceivedName(stored, *p.Name)
		if err != nil {
			return res, err
		}
		name = n
		res.Changed = append(res.Changed, "name")
	}
	if (p.Name != nil || p.Active != nil) && active {
		var other string
		err := tx.QueryRowContext(ctx, `SELECT name FROM item_modifier_groups WHERE is_active = 1 AND id <> ? AND lower(name) = lower(?) LIMIT 1`, p.ID, name).Scan(&other)
		if err == nil {
			return res, fmt.Errorf("a modifier group named %s already exists", name)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return res, fmt.Errorf("save modifier group: name check: %w", err)
		}
	}
	if p.Required != nil {
		required = *p.Required
		res.Changed = append(res.Changed, "required")
	}
	if p.MinSelect != nil {
		minSel = *p.MinSelect
		res.Changed = append(res.Changed, "min_select")
	}
	if p.MaxSelect != nil {
		maxSel = *p.MaxSelect
		res.Changed = append(res.Changed, "max_select")
	}
	if minSel < 0 || maxSel < 1 || minSel > maxSel || maxSel > MaxModifierSelect {
		return res, fmt.Errorf("choose at least %d and at most %d is not allowed: 0 ≤ at least ≤ at most ≤ %d, and at most ≥ 1", minSel, maxSel, MaxModifierSelect)
	}
	if required && minSel < 1 {
		return res, errors.New("a required modifier group must ask for at least 1 choice")
	}
	if exists && name != storedName {
		// A renamed group may offer other things: its options' allergen
		// declarations go (ut-docs#8365, review H-A). Options themselves clear
		// in migration 177's trigger; a trigger on the group table cannot
		// name the options table (migration 034 rebuilds both).
		if err := clearGroupOptionsAllergensTx(ctx, tx, p.ID); err != nil {
			return res, err
		}
	}
	if exists {
		if _, err := tx.ExecContext(ctx, `UPDATE item_modifier_groups SET name = ?, required = ?, min_select = ?, max_select = ?, is_active = ?, updated_at = datetime('now') WHERE id = ?`,
			name, boolToInt(required), minSel, maxSel, boolToInt(active), p.ID); err != nil {
			return res, fmt.Errorf("save modifier group: update: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `INSERT INTO item_modifier_groups (id, name, required, min_select, max_select, sort_order, is_active) VALUES (?, ?, ?, ?, ?, 0, ?)`,
			p.ID, name, boolToInt(required), minSel, maxSel, boolToInt(active)); err != nil {
			return res, fmt.Errorf("save modifier group: insert: %w", err)
		}
		res.Created = true
	}
	if p.SortOrder != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE item_modifier_groups SET sort_order = ?, updated_at = datetime('now') WHERE id = ?`, *p.SortOrder, p.ID); err != nil {
			return res, fmt.Errorf("save modifier group: sort order: %w", err)
		}
		res.Changed = append(res.Changed, "sort_order")
	}

	if p.Options != nil {
		if err := replaceOptionsTx(ctx, tx, p.ID, *p.Options, p.clearRenamedAllergens); err != nil {
			return res, err
		}
		res.Changed = append(res.Changed, "options")
	}
	if len(p.OptionTaxCodes) > 0 {
		changed, err := setOptionTaxCodesTx(ctx, tx, p.ID, p.OptionTaxCodes, true)
		if err != nil {
			return res, err
		}
		if len(changed) > 0 {
			res.Changed = append(res.Changed, "option_tax_codes")
		}
	}
	for _, id := range dedupeIDs(p.AttachCategoryIDs) {
		if err := requireRowTx(ctx, tx, `SELECT 1 FROM categories WHERE id = ? AND is_active = 1`, id, "category %s does not exist on this till or is deleted"); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO category_modifier_group_links (category_id, group_id, sort_order)
SELECT ?, ?, COALESCE(MAX(sort_order) + 1, 0) FROM category_modifier_group_links WHERE category_id = ?
ON CONFLICT(category_id, group_id) DO NOTHING`, id, p.ID, id); err != nil {
			return res, fmt.Errorf("save modifier group: attach category: %w", err)
		}
	}
	for _, id := range dedupeIDs(p.DetachCategoryIDs) {
		if err := requireRowTx(ctx, tx, `SELECT 1 FROM categories WHERE id = ?`, id, "category %s does not exist on this till"); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM category_modifier_group_links WHERE category_id = ? AND group_id = ?`, id, p.ID); err != nil {
			return res, fmt.Errorf("save modifier group: detach category: %w", err)
		}
	}
	for _, id := range dedupeIDs(p.AttachItemIDs) {
		if err := requireRowTx(ctx, tx, `SELECT 1 FROM items WHERE id = ?`, id, "item %s does not exist on this till"); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO item_modifier_group_links (item_id, group_id, sort_order)
SELECT ?, ?, COALESCE(MAX(sort_order) + 1, 0) FROM item_modifier_group_links WHERE item_id = ?
ON CONFLICT(item_id, group_id) DO NOTHING`, id, p.ID, id); err != nil {
			return res, fmt.Errorf("save modifier group: attach item: %w", err)
		}
	}
	for _, id := range dedupeIDs(p.DetachItemIDs) {
		if err := requireRowTx(ctx, tx, `SELECT 1 FROM items WHERE id = ?`, id, "item %s does not exist on this till"); err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM item_modifier_group_links WHERE item_id = ? AND group_id = ?`, id, p.ID); err != nil {
			return res, fmt.Errorf("save modifier group: detach item: %w", err)
		}
	}
	if len(p.AttachCategoryIDs)+len(p.DetachCategoryIDs) > 0 {
		res.Changed = append(res.Changed, "categories")
	}
	if len(p.AttachItemIDs)+len(p.DetachItemIDs) > 0 {
		res.Changed = append(res.Changed, "items")
	}
	res.Name = name
	return res, nil
}

// validateOptions checks a full option set before any write.
func validateOptions(opts []ModifierOption) error {
	if len(opts) > maxGroupOptions {
		return fmt.Errorf("a modifier group can have at most %d options", maxGroupOptions)
	}
	seen := map[string]bool{}
	for _, o := range opts {
		id, name := strings.TrimSpace(o.ID), strings.TrimSpace(o.Name)
		switch {
		case id == "":
			return errors.New("every option needs an id")
		case seen[id]:
			return fmt.Errorf("option id %s is listed twice", id)
		case name == "" || runeLen(name) > maxOptionNameRunes:
			return fmt.Errorf("option name %q must be 1–%d characters", name, maxOptionNameRunes)
		case o.PriceDeltaMinor < 0 || o.PriceDeltaMinor > maxOptionPriceDeltaMinor:
			return fmt.Errorf("option %s: the price change must be between 0 and %d", name, maxOptionPriceDeltaMinor)
		}
		seen[id] = true
	}
	return nil
}

// replaceOptionsTx makes opts the group's full ordered option set.
func replaceOptionsTx(ctx context.Context, tx *sql.Tx, groupID string, opts []ModifierOption, clearRenamedAllergens bool) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, name FROM item_modifier_options WHERE group_id = ?`, groupID)
	if err != nil {
		return fmt.Errorf("save modifier group: read options: %w", err)
	}
	stored := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return fmt.Errorf("save modifier group: read options: %w", err)
		}
		stored[id] = name
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("save modifier group: read options: %w", err)
	}
	// ut-docs#5871: every option name passes the single-line rule before any
	// write, so a refusal leaves the group's options untouched. An option
	// whose name equals the stored one (by id) is tolerated.
	checked := make(map[string]string, len(opts))
	for _, o := range opts {
		id := strings.TrimSpace(o.ID)
		var sp *string
		if prev, ok := stored[id]; ok {
			sp = &prev
		}
		n, err := checkReceivedName(sp, o.Name)
		if err != nil {
			return fmt.Errorf("option %s: %w", id, err)
		}
		checked[id] = n
	}
	listed := map[string]bool{}
	for i, o := range opts {
		id := strings.TrimSpace(o.ID)
		name := checked[id]
		listed[id] = true
		if prev, ok := stored[id]; ok {
			if clearRenamedAllergens && name != prev {
				if err := clearStaleAllergensTx(ctx, tx, AllergenOption, id); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE item_modifier_options SET name = ?, price_delta_minor = ?, sort_order = ?, is_active = ? WHERE id = ?`,
				name, o.PriceDeltaMinor, i, boolToInt(o.IsActive), id); err != nil {
				return fmt.Errorf("save modifier group: update option: %w", err)
			}
			continue
		}
		// An id that exists under ANOTHER group must never be moved here.
		if taken, err := rowExists(ctx, tx, `SELECT 1 FROM item_modifier_options WHERE id = ?`, id); err != nil {
			return fmt.Errorf("save modifier group: check option: %w", err)
		} else if taken {
			return fmt.Errorf("option id %s belongs to another modifier group", id)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO item_modifier_options (id, group_id, name, price_delta_minor, sort_order, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
			id, groupID, name, o.PriceDeltaMinor, i, boolToInt(o.IsActive)); err != nil {
			return fmt.Errorf("save modifier group: insert option: %w", err)
		}
	}
	for id := range stored {
		if !listed[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM item_modifier_options WHERE id = ?`, id); err != nil {
				return fmt.Errorf("save modifier group: delete option: %w", err)
			}
		}
	}
	return nil
}

// requireRowTx fails with msg (formatted with arg) unless query finds a row.
func requireRowTx(ctx context.Context, tx *sql.Tx, query, arg, msg string) error {
	ok, err := rowExists(ctx, tx, query, arg)
	if err != nil {
		return fmt.Errorf("save modifier group: %w", err)
	}
	if !ok {
		return fmt.Errorf(msg, arg)
	}
	return nil
}

// DeleteGroupIfExists is DeleteGroup (the same cascade to options, links
// and opt-outs; past sales unaffected) reporting whether a group was there
// to delete — delete_modifier_group's "already deleted" replay answer.
func (r *ModifierRepo) DeleteGroupIfExists(ctx context.Context, id string) (bool, error) {
	return deleteGroupIfExists(ctx, r.db, id)
}

// DeleteGroupIfExistsTx is DeleteGroupIfExists inside the caller's
// transaction (the cloud catalogue pull's tombstone, ut-docs#4491).
func (r *ModifierRepo) DeleteGroupIfExistsTx(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	return deleteGroupIfExists(ctx, tx, id)
}

func deleteGroupIfExists(ctx context.Context, ex execer, id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, errors.New("id required")
	}
	res, err := ex.ExecContext(ctx, `DELETE FROM item_modifier_groups WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete modifier group: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete modifier group: %w", err)
	}
	return n > 0, nil
}
