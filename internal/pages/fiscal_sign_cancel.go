package pages

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0044 amendment of 2026-12-27 (Proposed): a sale that was signed and then
// not stored is cancelled in the signed records. The German plugin does this in
// the sandbox only and answers "not-supported" otherwise; the entry then stays
// with the manager, as before.

const (
	fiscalRecordCancel = "sale_cancel"

	fiscalCancelInterval = 15 * time.Minute
	// fiscalCancelMaxAge: how long a signer knows a request again is not known,
	// so an older sale is for a person to look at.
	fiscalCancelMaxAge = 48 * time.Hour
	fiscalCancelBatch  = 20
	fiscalCancelMisses = 3 // a signer that is away is not asked twenty times
)

var fiscalCancels struct {
	sync.Mutex
	next map[*common.Deps]time.Time
}

// cancelSignedNoSales asks for the cancellation of every signed sale without a
// sale. The request is the same each time, so the signer can never cancel twice.
func cancelSignedNoSales(ctx context.Context, d *common.Deps, now time.Time) {
	fiscalCancels.Lock()
	defer fiscalCancels.Unlock()
	if now.Before(fiscalCancels.next[d]) {
		return
	}
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok {
		return
	}
	repo := data.NewFiscalSignJournalRepo(d.Db)
	rows, err := repo.ListCancellable(ctx, now.Add(-fiscalCancelMaxAge), fiscalCancelBatch)
	if err != nil {
		logging.L().Errorf("fiscal signing: read the sales to cancel: %v", err)
		return
	}
	misses := 0
	for _, e := range rows {
		stored, err := repo.SaleExists(ctx, e.SaleID)
		if err != nil {
			logging.L().Errorf("fiscal signing: %v", err)
			continue
		}
		if stored { // the store step reported an error, but the sale is there
			if _, err := repo.MarkHandled(ctx, e.SaleID); err != nil {
				logging.L().Errorf("fiscal signing: %v", err)
				continue
			}
			logging.ResolveProblems(fiscalSignedNoSaleProblemPrefix + e.SaleID)
			continue
		}
		if !signedByAccountInUse(ctx, d, e.UpdatedAt.UTC().Format(time.DateTime)) {
			continue // another account signed it: a manager decides
		}
		res := askFiscalRecord(ctx, d, fiscalRecordAsk{ID: e.SaleID, Kind: fiscalRecordCancel, At: e.UpdatedAt.UTC().Format(time.RFC3339), Sale: json.RawMessage(e.AskJSON)})
		if res != fiscalRecordTaken {
			if fiscalCancels.next == nil {
				fiscalCancels.next = map[*common.Deps]time.Time{}
			}
			fiscalCancels.next[d] = now.Add(fiscalCancelInterval)
			if misses++; res == fiscalRecordNotNeeded || misses == fiscalCancelMisses {
				return
			}
			continue
		}
		if _, err := repo.MarkHandled(context.WithoutCancel(ctx), e.SaleID); err != nil {
			logging.L().Errorf("fiscal signing: sale %s is cancelled at the signer, but not here: %v", e.SaleID, err)
			continue
		}
		logging.ResolveProblems(fiscalSignedNoSaleProblemPrefix + e.SaleID)
		if err := data.NewPOSRepo(d.Db).InsertAudit(context.WithoutCancel(ctx), nil, "system", "sale", e.SaleID, "fiscal_signed_no_sale_cancelled",
			map[string]any{"sale_type": e.SaleType, "amount_minor": e.AmountMinor, "currency": e.Currency}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("fiscal signing: audit the cancellation of %s: %v", e.SaleID, err)
		}
	}
}
