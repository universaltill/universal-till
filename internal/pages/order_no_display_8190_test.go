package pages

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8190 (ADR-0259 d6): every till surface shows display_no exactly as
// stored (12, B12, AA99) and keeps time order, never a numeric/lexical sort.

var boardNoRe8190 = regexp.MustCompile(`<span class="order-no-board" dir="ltr">(?:<a[^>]*>)?([^<]*)`)

func boardNos8190(body string) []string {
	var out []string
	for _, m := range boardNoRe8190.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestOrdersBoard_StoredOrderNoInTimeOrder8190(t *testing.T) {
	mux, _, dbase := newOrderStatusTestDeps(t)
	for _, s := range []struct {
		rcpt, no string
		age      int
	}{{"R-8190-b", "B12", 2}, {"R-8190-a", "12", 3}, {"R-8190-c", "13", 1}} { // inserted out of time order: rowid order != created_at order
		seedOrderStatusTestSale(t, dbase, "sale-"+s.rcpt, s.rcpt)
		if _, err := dbase.DB.Exec(`UPDATE sales SET display_no=?, created_at=datetime('now',?) WHERE receipt_no=?`, s.no, fmt.Sprintf("-%d minutes", s.age), s.rcpt); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/orders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, want := boardNos8190(rec.Body.String()), []string{"13", "B12", "12"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("board numbers = %q, want %q", got, want)
	}

	// The display-mode (second screen) board renders the same partial.
	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/orders", nil))
	if !strings.Contains(page.Body.String(), "data-display-board") {
		t.Fatalf("/orders must carry data-display-board: %q", page.Body.String())
	}
}

func TestKitchenDisplay_StoredOrderNoInTimeOrder8190(t *testing.T) {
	f := newKitchenDisplayFixture(t)
	ctx := context.Background()
	grill := f.station(t, "Grill", data.KitchenDestinationDisplay, "")
	if err := f.repo.SetCategoryStationRoutes(ctx, "cat-food", []string{grill}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		rcpt, no string
		age      int
	}{{"R-8190-b", "B12", 2}, {"R-8190-a", "12", 3}, {"R-8190-c", "13", 1}} { // inserted out of time order: rowid order != created_at order
		seedKitchenSale(t, f.dbase, s.rcpt, "itm-steak")
		if _, err := f.dbase.DB.Exec(`UPDATE sales SET display_no=?, created_at=datetime('now',?) WHERE receipt_no=?`, s.no, fmt.Sprintf("-%d minutes", s.age), s.rcpt); err != nil {
			t.Fatal(err)
		}
	}
	rec := f.get("/ui/kitchen-display/" + grill)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, want := boardNos8190(rec.Body.String()), []string{"13", "B12", "12"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kitchen display numbers = %q, want %q", got, want)
	}
}

func TestOrdersBoard_ReplicaKeepsPrimaryOrderAndStoredText8190(t *testing.T) {
	mux, dp, _ := newOrderStatusTestDeps(t)
	now := time.Now().UTC()
	newer, older := now.Add(-1*time.Minute).Format(time.RFC3339), now.Add(-2*time.Minute).Format(time.RFC3339)
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":[`+
			`{"receipt_no":"P-0001","display_no":"12","order_type":"takeaway","status":"ready","status_updated_at":%q,"created_at":%q},`+
			`{"receipt_no":"P-0002","display_no":"B12","order_type":"takeaway","status":"ready","status_updated_at":%q,"created_at":%q}`+
			`],"error":null}`, older, older, newer, newer) // oldest first: the replica must pass the primary's order through, not re-sort
	}))
	defer primary.Close()
	setReplicaSettings(t, dp.Settings, primary.URL, "b-123")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/orders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, want := boardNos8190(rec.Body.String()), []string{"12", "B12"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("replica numbers = %q, want %q", got, want)
	}
}

func TestRenderReceipt_OrderNoAsStored8190(t *testing.T) {
	funcs := httpx.FuncsFor("en")
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}
	for _, no := range []string{"12", "B12", "AA99"} {
		html, err := renderReceipt(funcs, "1-000000042", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0, withDisplayNo(no))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(html, `data-testid="receipt-order-no"`) || !strings.Contains(html, `<span class="order-no-value" dir="ltr">`+no+`</span>`) {
			t.Fatalf("%q: receipt order number not shown as stored: %s", no, html)
		}
	}
}

func TestOrderTracking_StoredOrderNo8190(t *testing.T) {
	dp, d := setupOrderTrackingDeps(t)
	tok := seedTrackedSale(t, d, "sale-8190", "R-8190")
	if _, err := d.Exec(`UPDATE sales SET display_no='B12' WHERE receipt_no='R-8190'`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerOrderTracking(mux, dp)
	rec := trackingGet(t, mux, "/o/"+tok)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `data-testid="tracking-order-no"`) || !strings.Contains(body, `<span class="order-no-value" dir="ltr">B12</span>`) {
		t.Fatalf("tracking page must show B12 as stored: %s", body)
	}
}

func TestPrintBuilders_OrderNoAsStored8190(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "sale8190", "R8190", "sale", "", 120, 0, 0)
	if _, err := dp.Db.Exec(`UPDATE sales SET display_no='B12' WHERE receipt_no='R8190'`); err != nil {
		t.Fatal(err)
	}
	doc, err := buildReceiptDoc(context.Background(), dp, "R8190")
	if err != nil {
		t.Fatal(err)
	}
	if doc.OrderNo != "B12" {
		t.Fatalf("receipt doc OrderNo = %q, want %q", doc.OrderNo, "B12")
	}

	kd, kdb := kitchenRoutingDeps(t)
	seedKitchenSale(t, kdb, "R8190K", "itm-steak")
	if _, err := kdb.DB.Exec(`UPDATE sales SET display_no='B12' WHERE receipt_no='R8190K'`); err != nil {
		t.Fatal(err)
	}
	tk, err := buildKitchenTicket(context.Background(), kd, "R8190K")
	if err != nil {
		t.Fatal(err)
	}
	if tk.OrderNo != "B12" {
		t.Fatalf("kitchen ticket OrderNo = %q, want %q", tk.OrderNo, "B12")
	}
}
