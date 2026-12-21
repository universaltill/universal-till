package pages

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8255: the customer the sale was made for shows on the receipt
// screen (and its browser-print copy), same lines as the paper receipt.

func render8255(t *testing.T, opts ...receiptOpt) string {
	t.Helper()
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}
	html, err := renderReceipt(httpx.FuncsFor("en"), "1-000000042", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return html
}

func TestRenderReceipt_CustomerBlock8255(t *testing.T) {
	html := render8255(t, withCustomer("Ada Lovelace", []string{"Acme Ltd", "1 Main St", "London N1"}))
	if !strings.Contains(html, `data-testid="receipt-customer"`) {
		t.Fatalf("no customer block: %s", html)
	}
	prev := -1
	for _, want := range []string{"Ada Lovelace", "Acme Ltd", "1 Main St", "London N1"} {
		i := strings.Index(html, want)
		if i < 0 || i < prev {
			t.Fatalf("%q missing or out of order (at %d, prev %d)", want, i, prev)
		}
		prev = i
	}
	if h := strings.Index(html, "Receipt #"); h < 0 || h > strings.Index(html, "Ada Lovelace") {
		t.Fatalf("customer block must sit below the receipt number")
	}
	for _, none := range []string{html2(t, withCustomer("", nil)), html2(t)} {
		if strings.Contains(none, "receipt-customer") {
			t.Fatalf("no customer must render no container: %s", none)
		}
	}
	esc := render8255(t, withCustomer("<b>x</b>", nil))
	if strings.Contains(esc, "<b>x</b>") || !strings.Contains(esc, "&lt;b&gt;x&lt;/b&gt;") {
		t.Fatalf("name not HTML-escaped")
	}
}

func html2(t *testing.T, opts ...receiptOpt) string { t.Helper(); return render8255(t, opts...) }

func TestTender_CustomerBlockInPrintCopy8255(t *testing.T) {
	mux, dp := newFiscalTestDeps(t)
	pinDefaultLocale(t, "en")
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith')`); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(context.Background(), keyReceiptShowCustomer, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	dp.Engine.SetCustomer("c1", "Zoe Smith")
	dp.Engine.SetCustomerLocale("tr")
	rec := fiscalTender(t, mux)
	if rec.Code != http.StatusOK {
		t.Fatalf("tender = %d", rec.Code)
	}
	html := rec.Body.String()
	if !strings.Contains(html, `class="receipt-card receipt-print-copy"`) {
		t.Fatalf("no print copy: %s", html)
	}
	if n := strings.Count(html, "Zoe Smith"); n != 2 {
		t.Fatalf("customer block count = %d, want 2 (screen + print copy)", n)
	}
}

func TestReceiptCustomerLines_FollowsDesignAndSale8255(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO customer_address (id, customer_id, kind, line1, city, postcode, country, valid_from, created_at, updated_at) VALUES ('a1','c1','address','1 High Street','Leeds','LS1 1AA','GB','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	on, off := receiptDesign{ShowCustomer: true}, receiptDesign{}
	if n, l := receiptCustomerLines(ctx, dp, on, "sale1"); n != "" || l != nil {
		t.Fatalf("sale without a customer: %q %v", n, l)
	}
	if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = 'c1' WHERE id = 'sale1'`); err != nil {
		t.Fatal(err)
	}
	n, l := receiptCustomerLines(ctx, dp, on, "sale1")
	if n != "Zoe Smith" || !strings.Contains(strings.Join(l, "|"), "1 High Street") {
		t.Fatalf("got %q %v", n, l)
	}
	// Parity with paper: same lines in the same order.
	if err := dp.Settings.Set(ctx, keyReceiptShowCustomer, "true"); err != nil {
		t.Fatal(err)
	}
	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(append([]string{n}, l...), "|")
	if !strings.Contains(strings.Join(doc.Meta, "|"), want) {
		t.Fatalf("paper Meta %q lacks screen lines %q", doc.Meta, want)
	}
	if n, l := receiptCustomerLines(ctx, dp, off, "sale1"); n != "" || l != nil {
		t.Fatalf("design off: %q %v", n, l)
	}
	if n, _ := receiptCustomerLines(ctx, dp, on, ""); n != "" {
		t.Fatalf("empty sale id: %q", n)
	}
	// A lookup failure drops the block, never the receipt.
	dp.Db.Close()
	if n, l := receiptCustomerLines(ctx, dp, on, "sale1"); n != "" || l != nil {
		t.Fatalf("lookup error: %q %v", n, l)
	}
}

func TestReceiptCustomerLines_ErasedCustomer8255(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = 'c1' WHERE id = 'sale1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = NULL WHERE id = 'sale1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`DELETE FROM customers WHERE id = 'c1'`); err != nil {
		t.Fatal(err)
	}
	if n, _ := receiptCustomerLines(ctx, dp, receiptDesign{ShowCustomer: true}, "sale1"); n != "" {
		t.Fatalf("erased customer: %q", n)
	}
}

// End to end through the tender handler: customer on the basket, setting on.
func TestTender_ReceiptScreenShowsCustomer8255(t *testing.T) {
	for _, on := range []bool{true, false} {
		mux, dp := newFiscalTestDeps(t)
		pinDefaultLocale(t, "en")
		if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith')`); err != nil {
			t.Fatal(err)
		}
		if on {
			if err := dp.Settings.Set(context.Background(), keyReceiptShowCustomer, "true"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		dp.Engine.SetCustomer("c1", "Zoe Smith")
		rec := fiscalTender(t, mux)
		if rec.Code != http.StatusOK {
			t.Fatalf("tender = %d: %s", rec.Code, rec.Body.String())
		}
		// The post-sale screen now shows the printed paper (owner 2026-12-16),
		// which carries the customer block in its own markup.
		got := strings.Contains(rec.Body.String(), "Zoe Smith")
		if got != on {
			t.Fatalf("setting on=%v but customer on screen=%v: %s", on, got, rec.Body.String())
		}
	}
}

// Review L2: under the shadow pilot (ADR-0124) the tender response carries no
// receipt markup, so no customer block or name either.
func TestTender_ShadowPilotSuppressedShowsNoCustomer8255(t *testing.T) {
	h := newShadowDocsHarness(t, "PT", receiptPolicyAlways)
	pinDefaultLocale(t, "en")
	if _, err := h.dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith')`); err != nil {
		t.Fatal(err)
	}
	if err := h.dp.Settings.Set(context.Background(), keyReceiptShowCustomer, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	h.dp.Engine.SetCustomer("c1", "Zoe Smith")
	rec := fiscalTender(t, h.mux)
	body := rec.Body.String()
	if !customerDocumentsSuppressed(context.Background(), h.dp) {
		t.Fatal("test setup: documents should be suppressed")
	}
	if strings.Contains(body, "receipt-customer") || strings.Contains(body, "Zoe Smith") {
		t.Fatalf("suppressed tender response shows the customer: %s", body)
	}
}
