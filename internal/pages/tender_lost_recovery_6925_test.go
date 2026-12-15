package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#6925: a client that lost the tender response asks /ui/basket for the
// last completed sale's receipt with X-UT-Tender-Lost.

const lostNoticeText = "This sale went through. The connection dropped before the receipt reached this screen."

func lostRecoveryMux(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, dp := newFiscalSignDeps(t)
	registerBasket(mux, dp)
	return mux, dp
}

func getBasket(mux *http.ServeMux, lost bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/ui/basket", nil)
	req.Header.Set("X-UT-Resync", "1")
	if lost {
		req.Header.Set("X-UT-Tender-Lost", "1")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func lastReceiptNo(t *testing.T, dp *common.Deps) string {
	t.Helper()
	var no string
	if err := dp.Db.QueryRow("SELECT receipt_no FROM sales ORDER BY rowid DESC LIMIT 1").Scan(&no); err != nil {
		t.Fatal(err)
	}
	return no
}

func TestUIBasket_TenderLost_ShowsLastSaleReceipt(t *testing.T) {
	mux, dp := lostRecoveryMux(t)
	scan(t, dp)
	tender := postTender(t, mux, commitCashTender)
	if tender.Code != http.StatusOK {
		t.Fatalf("tender = %d: %s", tender.Code, tender.Body.String())
	}
	rec := getBasket(mux, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "receipt-view") {
		t.Fatalf("want the receipt view, got %d: %s", rec.Code, body)
	}
	if no := lastReceiptNo(t, dp); !strings.Contains(body, no) {
		t.Fatalf("recovered view lacks receipt no %q: %s", no, body)
	}
	if !strings.Contains(body, lostNoticeText) || !strings.Contains(body, "receipt-recovered-notice") {
		t.Fatalf("recovered view lacks the notice: %s", body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	// The same inner view the tender response carried.
	start := strings.Index(tender.Body.String(), `id="basket">`)
	if start < 0 {
		t.Fatalf("tender body has no #basket: %s", tender.Body.String())
	}
	inner := tender.Body.String()[start+len(`id="basket">`):]
	if end := strings.Index(inner, "</div><"); end > 0 {
		inner = inner[:end]
	}
	if inner != "" && !strings.Contains(body, strings.TrimSpace(inner)[:min(200, len(strings.TrimSpace(inner)))]) {
		t.Fatalf("recovered view differs from the tender's view")
	}
}

func TestUIBasket_WithoutLostHeader_ShowsLiveBasket(t *testing.T) {
	mux, dp := lostRecoveryMux(t)
	scan(t, dp)
	postTender(t, mux, commitCashTender)
	rec := getBasket(mux, false)
	if strings.Contains(rec.Body.String(), "receipt-view") || strings.Contains(rec.Body.String(), "receipt-recovered-notice") {
		t.Fatalf("a plain re-read must show the live basket: %s", rec.Body.String())
	}
}

func TestUIBasket_TenderLost_InFlight_LiveBasketAndHeader(t *testing.T) {
	mux, dp := lostRecoveryMux(t)
	scan(t, dp)
	postTender(t, mux, commitCashTender)
	if !dp.Engine.TryBeginTender() { // also clears the marker; re-record below
		t.Fatal("claim refused")
	}
	defer dp.Engine.EndTender()
	dp.Engine.RecordCompletedSale(pos.CompletedSale{SaleID: "x", ReceiptNo: "R-X", ViewHTML: "<p>x</p>"})
	rec := getBasket(mux, true)
	if rec.Header().Get("X-UT-Tender-In-Flight") != "1" || strings.Contains(rec.Body.String(), "receipt-view") {
		t.Fatalf("in flight: header=%q body=%s", rec.Header().Get("X-UT-Tender-In-Flight"), rec.Body.String())
	}
}

func TestUIBasket_TenderLost_SuppressedMarketShowsSaleRecorded(t *testing.T) {
	mux, dp := lostRecoveryMux(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "PT" })
	scan(t, dp)
	tender := postTender(t, mux, commitCashTender)
	if tender.Code != http.StatusOK {
		t.Fatalf("tender = %d: %s", tender.Code, tender.Body.String())
	}
	rec := getBasket(mux, true)
	body := rec.Body.String()
	if !strings.Contains(body, "receipt-view") || !strings.Contains(body, "receipt-recovered-notice") {
		t.Fatalf("want the recorded-sale view: %s", body)
	}
	if strings.Contains(body, "receipt-print") {
		t.Fatalf("suppressed market must not offer print: %s", body)
	}
}

func TestUIBasket_TenderLost_AfterScanShowsLiveBasket(t *testing.T) {
	mux, dp := lostRecoveryMux(t)
	scan(t, dp)
	postTender(t, mux, commitCashTender)
	scan(t, dp)
	rec := getBasket(mux, true)
	if strings.Contains(rec.Body.String(), "receipt-view") {
		t.Fatalf("a basket edited after the sale must not show the receipt: %s", rec.Body.String())
	}
}

func TestTender_CancelledClientStillRecordsRecoverableReceipt(t *testing.T) {
	mux, dp := lostRecoveryMux(t)
	scan(t, dp)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prev := tenderCommittedHook
	tenderCommittedHook = func(engine *pos.Service) {
		if engine == dp.Engine {
			cancel() // the client drops once the sale is committed
		}
	}
	t.Cleanup(func() { tenderCommittedHook = prev })
	postTenderCtx(t, mux, ctx, commitCashTender)
	tenderCommittedHook = prev

	rec := getBasket(mux, true)
	body := rec.Body.String()
	no := lastReceiptNo(t, dp)
	if !strings.Contains(body, "receipt-view") || !strings.Contains(body, no) {
		t.Fatalf("want the real receipt %q after a dropped client: %s", no, body)
	}
}

// The kiosk engine never gets a marker (ADR-0020): only the cashier handler
// records one, and the self-order route file must not.
func TestKioskCheckout_RecordsNoCompletedSale(t *testing.T) {
	_, dp := lostRecoveryMux(t)
	src, err := os.ReadFile("internal/pages/self_order_shop.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "RecordCompletedSale") {
		t.Fatal("self_order_shop.go must not record a completed sale")
	}
	if _, ok := dp.Engine.RecoverCompletedSale(""); ok {
		t.Fatal("fresh engine must have nothing to recover")
	}
}
