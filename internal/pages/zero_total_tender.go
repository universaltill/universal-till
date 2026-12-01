package pages

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// keyZeroTotalCompletes is the dark flag (ut-docs#7592, SALE-1): a basket
// that comes to 0.00 completes with no payment. Exactly "true" after
// TrimSpace switches it on; anything else, or a read error, is off.
const keyZeroTotalCompletes = "pos.zero_total_completes"

// zeroTotalSaleEnabled reports whether a 0.00 basket may be completed with no
// payment on this till: the flag is on AND this is a main/standalone till
// (an additional till keeps today's refusal: its replayed journal must not
// carry a sale the main till has not agreed to record without a tender).
// The till-role read fails closed: d.SyncPrimaryURL swallows a read error
// (reads as main), so IsReplica's error is checked here instead (review).
func zeroTotalSaleEnabled(ctx context.Context, d *common.Deps) bool {
	if d.Settings == nil {
		return false
	}
	v, ok, err := d.Settings.Get(ctx, keyZeroTotalCompletes)
	if err != nil || !ok || strings.TrimSpace(v) != "true" {
		return false
	}
	replica, err := d.Settings.IsReplica(ctx)
	return err == nil && !replica
}
