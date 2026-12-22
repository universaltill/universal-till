package pages

import (
	"context"
	"errors"
	"net/http"
	"sync"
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
//   - receipt policy "never", or a refund (never asked): right after the
//     tender (printReceiptAsync). A market that withholds customer documents
//     (ADR-0124) gets no pulse: its shadow till's cash goes through the
//     shop's certified system.
//
// Once per sale, audited on the sale, so the route is never a free "No sale"
// (that one is gated and counted: no_sale_api.go).

// saleDrawerOpenedAction is the audit action of a drawer opened for a sale
// with no receipt printed.
const saleDrawerOpenedAction = "drawer_opened_no_receipt"

// errSaleNotFound: no sale has that receipt number.
var errSaleNotFound = errors.New("sale not found")

// saleDrawerWindow is how long after a sale "No receipt" may still open the
// drawer: the receipt screen of the sale just taken, never an old receipt.
const saleDrawerWindow = 10 * time.Minute

// saleDrawerMode says who asks for the pulse.
type saleDrawerMode int

const (
	// drawerOnNoReceipt: the receipt screen's "No receipt" answer.
	drawerOnNoReceipt saleDrawerMode = iota
	// drawerAfterTender: the post-tender step, when no receipt will print
	// and nobody is asked (policy never, a refund).
	drawerAfterTender
)

// saleDrawerMu serialises check, pulse and marker, so two requests at once
// open the drawer once.
var saleDrawerMu sync.Mutex

// openSaleDrawer kicks the drawer for a sale paid (in part) in cash, once,
// and only for the sale just taken. opened is false when there was nothing
// to do (no cash, too old, already opened, the receipt opens it).
func openSaleDrawer(ctx context.Context, d *common.Deps, receiptNo, actorID string, mode saleDrawerMode) (opened bool, err error) {
	repo := data.NewPOSRepo(d.Db)
	detail, ok, err := repo.GetSaleDetail(ctx, receiptNo)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, errSaleNotFound
	}
	if detail.Status != "completed" || !saleHasCash(detail) || !saleIsRecent(detail.CreatedAt, time.Now()) {
		return false, nil
	}
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil {
		return false, err
	}
	switch mode {
	case drawerOnNoReceipt:
		// Under "always" the printed receipt already opened the drawer.
		if cfg.ReceiptPolicy == receiptPolicyAlways {
			return false, nil
		}
	case drawerAfterTender:
		// A receipt that prints carries its own pulse; a sale under "ask"
		// waits for the cashier's answer (a refund is never asked).
		if cfg.AutoPrint || (cfg.ReceiptPolicy != receiptPolicyNever && detail.SaleType == "sale") {
			return false, nil
		}
	}
	saleDrawerMu.Lock()
	defer saleDrawerMu.Unlock()
	done, err := repo.HasAuditEntry(ctx, "sale", receiptNo, saleDrawerOpenedAction)
	if err != nil {
		return false, err
	}
	if done {
		return false, nil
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

// saleIsRecent: the sale was taken within saleDrawerWindow of now. An
// unreadable time is not recent (fail closed).
func saleIsRecent(createdAt string, now time.Time) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, createdAt); err == nil {
			age := now.Sub(t)
			return age >= -time.Minute && age <= saleDrawerWindow
		}
	}
	return false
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
		opened, err := openSaleDrawer(ctx, d, r.PathValue("receiptNo"), getSessionUserID(r), drawerOnNoReceipt)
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

// openSaleDrawerAfterTender is printReceiptAsync's drawer step. A failure is
// logged only: the sale stands and the cashier opens the drawer by hand. A
// till with no drawer printer is no failure worth a line per sale.
func openSaleDrawerAfterTender(ctx context.Context, d *common.Deps, receiptNo, actorID string) {
	_, err := openSaleDrawer(ctx, d, receiptNo, actorID, drawerAfterTender)
	if err != nil && !errors.Is(err, print.ErrNoDrawerPrinter) && !errors.Is(err, print.ErrDrawerUnsupported) {
		logging.L().Warnf("sale drawer: %s: %v", receiptNo, err)
	}
}
