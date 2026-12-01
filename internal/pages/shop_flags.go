package pages

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// refuseNonCashOvertenderKey is the shop-wide dark flag for ut-docs#7590.
const refuseNonCashOvertenderKey = "payments.refuse_noncash_overtender"

// shopFlagOn reads a shop-wide dark flag from the settings table: only the
// exact value "true" (after TrimSpace) is on; a missing value, any other
// value or a read error is off. Precedent: reports.cloud_staff_breakdown.
func shopFlagOn(ctx context.Context, d *common.Deps, key string) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	v, _, err := d.Settings.Get(ctx, key)
	return err == nil && strings.TrimSpace(v) == "true"
}
