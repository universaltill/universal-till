package pages

import (
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7941 review: the sale page's "Refund this line" button shows only on
// a line that can still be refunded — never on a fully refunded line, a gift
// voucher row (vouchers are not sale lines and are never refunded here), a
// return or a voided sale.

const refundLineBtn = `data-testid="refund-this-line"`

func TestJournalDetail_RefundLineButtonOnRefundableLine(t *testing.T) {
	mux, d := newJournalMux(t)
	seedJournalPageSale(t, d, "sale-1", "R-100", "sale")

	body := refundJournalGet(t, mux, "/journal/R-100")
	if !strings.Contains(body, refundLineBtn) || !strings.Contains(body, `href="/refund/R-100?line=0"`) {
		t.Fatalf("a refundable line must carry the Refund this line button to ?line=0:\n%s", body)
	}
}

func TestJournalDetail_NoRefundLineButtonOnFullyRefundedLine(t *testing.T) {
	mux, d := newJournalMux(t)
	seedJournalPageSale(t, d, "sale-1", "R-100", "sale")
	// A completed return of that one line (same item, price, mode, qty 1).
	seedJournalPageSale(t, d, "sale-2", "R-101", "return")
	seedRefundLinkPage(t, d, "sale-2", "sale-1")
	if _, err := d.Db.Exec(`UPDATE sale_lines SET refund_of_line_id = 'sale-1-l1' WHERE id = 'sale-2-l1'`); err != nil {
		t.Fatal(err)
	}

	if body := refundJournalGet(t, mux, "/journal/R-100"); strings.Contains(body, refundLineBtn) {
		t.Fatalf("a fully refunded line must not offer Refund this line:\n%s", body)
	}
	if body := refundJournalGet(t, mux, "/journal/R-101"); strings.Contains(body, refundLineBtn) {
		t.Fatalf("a return's lines must not offer Refund this line:\n%s", body)
	}
}

func TestJournalDetail_NoRefundLineButtonOnVoidedSale(t *testing.T) {
	mux, d := newJournalMux(t)
	seedJournalPageSale(t, d, "sale-1", "R-100", "sale")
	if _, err := d.Db.Exec(`UPDATE sales SET status = 'voided', voided_at = datetime('now') WHERE id = 'sale-1'`); err != nil {
		t.Fatal(err)
	}
	if body := refundJournalGet(t, mux, "/journal/R-100"); strings.Contains(body, refundLineBtn) {
		t.Fatalf("a voided sale must not offer Refund this line:\n%s", body)
	}
}

func TestJournalDetail_NoRefundLineButtonOnGiftVoucherRow(t *testing.T) {
	mux, d := newJournalMux(t)
	seedJournalPageSale(t, d, "sale-1", "R-100", "sale")
	for _, q := range []string{
		`UPDATE sales SET voucher_issue_total = 2500, total = total + 2500 WHERE id = 'sale-1'`,
		`INSERT INTO vouchers(id, holder_label, original_amount, balance, currency, issued_sale_id) VALUES ('GV-7941', 'Sam', 2500, 2500, 'GBP', 'sale-1')`,
		`INSERT INTO voucher_transactions(id, voucher_id, sale_id, type, amount) VALUES ('vt1', 'GV-7941', 'sale-1', 'issue', 2500)`,
	} {
		if _, err := d.Db.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	body := refundJournalGet(t, mux, "/journal/R-100")
	row := regexp.MustCompile(`(?s)<tr data-testid="journal-voucher-issue">.*?</tr>`).FindString(body)
	if row == "" {
		t.Fatalf("premise: the voucher row renders:\n%s", body)
	}
	if strings.Contains(row, refundLineBtn) {
		t.Fatalf("a gift voucher row must not offer Refund this line: %s", row)
	}
	// The goods line keeps its button, and every row has the same cell count.
	if strings.Count(body, refundLineBtn) != 1 {
		t.Fatalf("want exactly one Refund this line button (the goods line), got %d", strings.Count(body, refundLineBtn))
	}
	if got := strings.Count(row, "<td"); got != 7 {
		t.Fatalf("the voucher row must keep the table's 7 columns, got %d: %s", got, row)
	}
}
