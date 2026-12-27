package data

import (
	"context"
	"errors"
	"fmt"
)

// Refusals of SetManyBeforeFirstSale.
var (
	ErrShopHasSales     = errors.New("the shop already has sales")
	ErrShopHasHeldSales = errors.New("a sale is on hold")
)

// SetManyBeforeFirstSale is SetMany for a change that would give recorded
// amounts another meaning (the shop's currency): it is refused, nothing
// written, once a sale is recorded, held back from another till, or parked.
// The check and the write are one transaction, and every transaction here takes
// the write lock at once (BEGIN IMMEDIATE), so no sale can land between them.
func (r *SettingsRepo) SetManyBeforeFirstSale(ctx context.Context, kv map[string]string) error {
	return r.setMany(ctx, kv, setManyHooks{before: func(ctx context.Context, tx SyncQuerier) error {
		var sales, held bool
		if err := tx.QueryRowContext(ctx, `SELECT
	EXISTS(SELECT 1 FROM sales WHERE status IN ('completed', 'voided')) OR EXISTS(SELECT 1 FROM sync_journal_quarantine),
	EXISTS(SELECT 1 FROM held_sales)`).Scan(&sales, &held); err != nil {
			return fmt.Errorf("look for sales: %w", err)
		}
		switch {
		case sales:
			return ErrShopHasSales
		case held:
			return ErrShopHasHeldSales
		}
		return nil
	}})
}
