package pages

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// Owner 2026-12-22: a cash sale must open the drawer whether or not a
// receipt is printed. The printed receipt carries the pulse itself
// (buildReceiptDocIn sets KickDrawer for cash); without paper the drawer
// gets the pulse alone (print.OpenDrawer), at most once per sale:
//   - receipt policy "ask": the receipt screen's "No receipt" answer
//     (POST /api/print/receipt/{receiptNo}/drawer);
//   - receipt policy "never": right after the tender (printReceiptAsync).
//
// Once per sale, audited on the sale, so the route is never a free "No sale"
// (that one is gated and counted: no_sale_api.go).

// saleDrawerOpenedAction is the audit action of a drawer opened for a sale
// with no receipt printed.
const saleDrawerOpenedAction = "drawer_opened_no_receipt"

// errSaleNotFound: no sale has that receipt number.
var errSaleNotFound = errors.New("sale not found")

// openSaleDrawer kicks the drawer for a sale paid (in part) in cash, once.
// opened is false when there was nothing to do (no cash, already opened).
func openSaleDrawer(ctx context.Context, d *common.Deps, receiptNo, actorID string) (opened bool, err error) {
	repo := data.NewPOSRepo(d.Db)
	detail, ok, err := repo.GetSaleDetail(ctx, receiptNo)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, errSaleNotFound
	}
	if !saleHasCash(detail) {
		return false, nil
	}
	done, err := repo.HasAuditEntry(ctx, "sale", receiptNo, saleDrawerOpenedAction)
	if err != nil {
		return false, err
	}
	if done {
		return false, nil
	}
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil {
		return false, err
	}
	if err := print.OpenDrawer(ctx, cfg); err != nil {
		return false, err
	}
	// The drawer is open: record it even if the caller has gone.
	wctx := context.WithoutCancel(ctx)
	if err := repo.InsertAudit(wctx, nil, actorID, "sale", receiptNo, saleDrawerOpenedAction,
		map[string]any{"receipt_policy": cfg.ReceiptPolicy}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Errorf("sale drawer: opened for %s but not recorded: %v", receiptNo, err)
	}
	return true, nil
}

// saleHasCash: the same test the printed receipt uses for its pulse
// (buildReceiptDocIn; a cash-type method other than "cash" is #5829).
func saleHasCash(detail data.SaleDetail) bool {
	for _, p := range detail.Payments {
		if p.Method == "cash" {
			return true
		}
	}
	return false
}

func registerSaleDrawerAPI(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/print/receipt/{receiptNo}/drawer", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		opened, err := openSaleDrawer(ctx, d, r.PathValue("receiptNo"), getSessionUserID(r))
		switch {
		case errors.Is(err, errSaleNotFound):
			writeNoSaleError(w, http.StatusNotFound, "not_found", "no sale has this receipt number")
		case errors.Is(err, print.ErrNoDrawerPrinter), errors.Is(err, print.ErrDrawerUnsupported):
			writeNoSaleError(w, http.StatusConflict, "no_drawer_printer", "no receipt printer can open the cash drawer")
		case err != nil:
			logging.L().Warnf("sale drawer: %v", err)
			writeNoSaleError(w, http.StatusServiceUnavailable, "drawer_kick_failed", "the cash drawer could not be opened")
		default:
			writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"opened": opened}, "error": nil})
		}
	})
}
