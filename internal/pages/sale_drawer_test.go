package pages

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// Owner 2026-12-22: a cash sale whose customer wants no receipt must still
// open the drawer. "No receipt" on the receipt screen asks for the drawer
// pulse only (no paper), once per sale; a sale with no cash opens nothing.

func newSaleDrawerDeps(t *testing.T, policy string) (*http.ServeMux, *common.Deps, string) {
	t.Helper()
	mux, dp := newPrintAPITestDeps(t)
	dev := filepath.Join(t.TempDir(), "lp0")
	if err := os.WriteFile(dev, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"printer.mode": "device", "printer.device": dev, "printer.drawer_pin": "2", "printer.receipt_policy": policy} {
		if err := dp.Settings.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	return mux, dp, dev
}

func postSaleDrawer(mux *http.ServeMux, receiptNo string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/print/receipt/"+receiptNo+"/drawer", nil))
	return rec
}

func readDev(t *testing.T, dev string) []byte {
	t.Helper()
	b, err := os.ReadFile(dev)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSaleDrawer_NoReceiptOnCashSaleSendsOnlyThePulseOnce(t *testing.T) {
	mux, dp, dev := newSaleDrawerDeps(t, "ask")
	seedReceiptSale(t, dp, "s-cash", "R-CASH", "sale", "", 400, 0, 0)

	if rec := postSaleDrawer(mux, "R-CASH"); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if got, want := readDev(t, dev), print.DrawerKickBytes(2); !bytes.Equal(got, want) {
		t.Fatalf("printer got %q, want only the drawer pulse %q", got, want)
	}
	if ok, _ := data.NewPOSRepo(dp.Db).HasAuditEntry(context.Background(), "sale", "R-CASH", saleDrawerOpenedAction); !ok {
		t.Fatal("the drawer open must be audited on the sale")
	}
	// A second press (or a replayed request) never opens it again: it is
	// not a free "No sale".
	if rec := postSaleDrawer(mux, "R-CASH"); rec.Code != http.StatusOK {
		t.Fatalf("second press status %d", rec.Code)
	}
	if got := readDev(t, dev); !bytes.Equal(got, print.DrawerKickBytes(2)) {
		t.Fatalf("second press sent more bytes: %q", got)
	}
}

func TestSaleDrawer_CardSaleOpensNothing(t *testing.T) {
	mux, dp, dev := newSaleDrawerDeps(t, "ask")
	seedReceiptSale(t, dp, "s-card", "R-CARD", "sale", "", 400, 0, 0)
	if _, err := dp.Db.Exec(`UPDATE payments SET method_id='card' WHERE sale_id='s-card'`); err != nil {
		t.Fatal(err)
	}
	if rec := postSaleDrawer(mux, "R-CARD"); rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if got := readDev(t, dev); len(got) != 0 {
		t.Fatalf("a card sale must not open the drawer, printer got %q", got)
	}
}

func TestSaleDrawer_UnknownReceiptIs404(t *testing.T) {
	mux, _, dev := newSaleDrawerDeps(t, "ask")
	if rec := postSaleDrawer(mux, "R-NONE"); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if got := readDev(t, dev); len(got) != 0 {
		t.Fatalf("printer got %q", got)
	}
}

// With receipt policy "never" nobody is asked, so the cash sale opens the
// drawer by itself right after the tender.
func TestSaleDrawer_PolicyNeverOpensDrawerAfterCashSale(t *testing.T) {
	_, dp, dev := newSaleDrawerDeps(t, "never")
	seedReceiptSale(t, dp, "s-never", "R-NEVER", "sale", "", 400, 0, 0)
	printReceiptAsync(dp, "R-NEVER", "u1", "")
	dp.AsyncWork.Wait()
	if got, want := readDev(t, dev), print.DrawerKickBytes(2); !bytes.Equal(got, want) {
		t.Fatalf("printer got %q, want only the drawer pulse %q", got, want)
	}
}

// With policy "ask" the tender itself opens nothing: the cashier's answer
// does (Print receipt = the receipt's own pulse, No receipt = the pulse alone).
func TestSaleDrawer_PolicyAskWaitsForTheAnswer(t *testing.T) {
	_, dp, dev := newSaleDrawerDeps(t, "ask")
	seedReceiptSale(t, dp, "s-ask", "R-ASK", "sale", "", 400, 0, 0)
	printReceiptAsync(dp, "R-ASK", "u1", "")
	dp.AsyncWork.Wait()
	if got := readDev(t, dev); len(got) != 0 {
		t.Fatalf("policy ask: the tender must not print or kick, printer got %q", got)
	}
}
