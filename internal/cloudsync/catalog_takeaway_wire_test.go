package cloudsync

import (
	"context"
	"database/sql"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// The hooks that keep the charged takeaway rate in step with a pulled tax
// code reach the pull.
func TestCatalogOptionsCarryTheTakeawayHooks(t *testing.T) {
	moved, bumped := false, false
	opt := catalogOptions(Hooks{
		CatalogTakeawayRateMoved: func(context.Context, *sql.Tx, string, data.TaxRates, data.TaxRates) (bool, error) {
			moved = true
			return true, nil
		},
		CatalogTakeawayChargeChanged: func() { bumped = true },
	})
	if opt.TakeawayRateMoved == nil || opt.TakeawayChargeChanged == nil {
		t.Fatal("a takeaway hook does not reach the catalogue pull")
	}
	if _, err := opt.TakeawayRateMoved(t.Context(), nil, "", data.TaxRates{}, data.TaxRates{}); err != nil {
		t.Fatal(err)
	}
	opt.TakeawayChargeChanged()
	if !moved || !bumped {
		t.Errorf("moved = %v, bumped = %v", moved, bumped)
	}
}
