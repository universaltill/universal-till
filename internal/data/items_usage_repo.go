package data

import (
	"context"
	"database/sql"
)

// ItemToolsUsage says whether the shop has any modifier group and any option
// set at all. The Items page reads it so a shop-type template never tucks
// away a section the shop already uses (ADR-0190 amendment 6, ut-docs#7429).
type ItemToolsUsage struct {
	ModifierGroups bool
	OptionSets     bool
}

// ItemsUsageRepo answers "is this Items section in use?".
type ItemsUsageRepo struct{ db *sql.DB }

// NewItemsUsageRepo returns the repository over db.
func NewItemsUsageRepo(db *sql.DB) *ItemsUsageRepo { return &ItemsUsageRepo{db: db} }

// InUse reports the two facts in one round trip. Any row counts: active or
// deactivated, assigned to an item or not (a manager half-way through
// setting a group up must not lose the row). Each EXISTS stops at the first
// row of the table's primary b-tree, so the cost does not grow with the
// catalogue; nothing is cached.
func (r *ItemsUsageRepo) InUse(ctx context.Context) (ItemToolsUsage, error) {
	var u ItemToolsUsage
	err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM item_modifier_groups), EXISTS(SELECT 1 FROM option_sets)`,
	).Scan(&u.ModifierGroups, &u.OptionSets)
	if err != nil {
		return ItemToolsUsage{}, err
	}
	return u, nil
}
