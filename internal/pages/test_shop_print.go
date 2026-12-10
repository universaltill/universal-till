package pages

import (
	"context"

	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// testShopLine is the ADR-0204 printed line in locale, or "" for a real shop.
// It reads the cached entitlement only (no network; a read error is a real
// shop), so it never delays or blocks a print (ut-docs#8080).
func testShopLine(ctx context.Context, d *common.Deps, locale string) string {
	if !isTestShop(ctx, d) {
		return ""
	}
	return httpx.T(locale, "test_mode.receipt_line")
}

// isTestShop reports the cached test-shop flag. It lives here, not in the
// sale handler files, which must never import internal/entitlement (ADR-0060
// §5/§7): the flag is display-only and never gates a sale.
func isTestShop(ctx context.Context, d *common.Deps) bool {
	return d != nil && d.Settings != nil && entitlement.TestShop(ctx, d.Settings)
}

// testLineFor is the TEST line for a stored document: the row's own stamp
// (ut-docs#8080 slice 2) when it has one, else (NULL: written before
// migration 148) the shop's current cached flag, as slice 1 did.
func testLineFor(ctx context.Context, d *common.Deps, stamp *bool, locale string) string {
	if stamp == nil {
		return testShopLine(ctx, d, locale)
	}
	if !*stamp {
		return ""
	}
	return httpx.T(locale, "test_mode.receipt_line")
}
