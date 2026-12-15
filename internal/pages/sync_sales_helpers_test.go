package pages

import (
	"context"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Test-only wrappers (ut-docs#7597): production replays through
// applyJournalWith with the switch read once per request, so these would be
// dead code in the desktop build (guard-deadcode-baseline).

// applyJournal replays one journaled sale, reading the widened-quarantine
// switch itself.
func applyJournal(ctx context.Context, d *common.Deps, tillID string, j journalSale) (applied bool, quarantineReason string, err error) {
	return applyJournalWith(ctx, d, tillID, j, journalQuarantineWidened(ctx, d))
}

// invalidJournalFields joins journalFieldProblems' texts, as the old single
// field check returned them.
func invalidJournalFields(s data.SaleDetail, configuredCurrency string) string {
	parts, _ := journalFieldProblems(s, configuredCurrency)
	return strings.Join(parts, ", ")
}
