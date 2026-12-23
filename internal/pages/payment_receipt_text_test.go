package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// A payment plugin's approve answer may carry an optional plain-text
// `receipt_text` (the provider's own slip). Core stores it with the payment
// row and prints it under the tender lines. Provider-neutral: core knows only
// the field name.

func TestReceiptText_PluginReported(t *testing.T) {
	long := strings.Repeat("a", maxReceiptTextChars)
	for _, c := range []struct {
		name string
		resp string
		want string
		ok   bool
	}{
		{"plain", `{"receipt_text":"LINE1\nLINE2"}`, "LINE1\nLINE2", true},
		{"control chars stripped, newline kept", "{\"receipt_text\":\"A\\u0007B\\r\\nC\\tD\\u001b[0m\"}", "AB\nC D[0m", true},
		{"trailing blank lines trimmed", `{"receipt_text":"X\n\n  \n"}`, "X", true},
		{"empty", `{"receipt_text":""}`, "", false},
		{"blank only", `{"receipt_text":" \n "}`, "", false},
		{"absent", `{"outcome":"approved"}`, "", false},
		{"wrong type", `{"receipt_text":7}`, "", false},
		{"not json", `nope`, "", false},
		{"empty resp", ``, "", false},
		{"exactly max", `{"receipt_text":"` + long + `"}`, long, true},
		{"over max is ignored whole", `{"receipt_text":"` + long + `b"}`, "", false},
	} {
		got, ok := pluginReportedReceiptText(json.RawMessage(c.resp))
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got (%q,%v), want (%q,%v)", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestReceiptText_AuthorizeTipMinor(t *testing.T) {
	for _, c := range []struct {
		name        string
		amount, tip int64
		want        int64
	}{
		{"no tip", 1200, 0, 0},
		{"tip inside amount", 1200, 200, 200},
		{"tip equals amount", 200, 200, 200},
		{"tip above amount is dropped", 200, 201, 0},
		{"negative tip is dropped", 1200, -5, 0},
	} {
		p := pos.PaymentInput{Amount: money.FromMinor(c.amount), TipAmount: money.FromMinor(c.tip)}
		if got := authorizeTipMinor(p); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

// End to end: the slip lands on the payment row and on the receipt (screen
// paper and print text); a sale whose plugin sends none is unchanged.
func TestReceiptText_StoredAndPrinted(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"ref-1"` }, `,"receipt_text":"MERCHANT COPY\nAPPROVED 1234\u0007"`)
	rig.sell(t, `[{"method":"demopay","amount":120}]`)

	var stored sql.NullString
	if err := rig.dp.Db.QueryRow(`SELECT receipt_text FROM payments LIMIT 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.String != "MERCHANT COPY\nAPPROVED 1234" {
		t.Fatalf("stored receipt_text = %q", stored.String)
	}
	doc, err := customerReceiptDoc(context.Background(), rig.dp, rig.receiptNo(t, 1), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.PaymentSlip) != 2 || doc.PaymentSlip[0] != "MERCHANT COPY" || doc.PaymentSlip[1] != "APPROVED 1234" {
		t.Fatalf("doc.PaymentSlip = %q", doc.PaymentSlip)
	}
}

func TestReceiptText_AbsentChangesNothing(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"ref-1"` }, "")
	rig.sell(t, `[{"method":"demopay","amount":120}]`)
	var stored sql.NullString
	if err := rig.dp.Db.QueryRow(`SELECT receipt_text FROM payments LIMIT 1`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored.Valid {
		t.Fatalf("receipt_text = %q, want NULL", stored.String)
	}
	doc, err := customerReceiptDoc(context.Background(), rig.dp, rig.receiptNo(t, 1), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.PaymentSlip) != 0 {
		t.Fatalf("doc.PaymentSlip = %q, want none", doc.PaymentSlip)
	}
}

// returnSlip reads the receipt number and the stored slip of the one return.
func returnSlip(t *testing.T, rig *refCardRig) (receiptNo string, slip sql.NullString) {
	t.Helper()
	if err := rig.dp.Db.QueryRow(`SELECT s.receipt_no, p.receipt_text FROM sales s JOIN payments p ON p.sale_id = s.id WHERE s.sale_type = 'return'`).
		Scan(&receiptNo, &slip); err != nil {
		t.Fatalf("read the return's payment: %v", err)
	}
	return receiptNo, slip
}

// ut-docs#8596: a payment plugin's refund answer may carry the provider's
// refund slip too. It is kept with the return's payment and printed on the
// refund receipt, sanitised like a sale's; the sale's own slip is not repeated.
func TestReceiptText_RefundSlipStoredAndPrinted(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"ref-1"` }, `,"receipt_text":"SALE COPY"`)
	rig.sell(t, `[{"method":"demopay","amount":120}]`)
	refundRespOverrides.Store(rig.dp.Db, `{"outcome":"refunded","receipt_text":"REFUND COPY\r\nAPPROVED 77\u0007"}`)
	t.Cleanup(func() { refundRespOverrides.Delete(rig.dp.Db) })
	rig.refund(t, rig.receiptNo(t, 1))

	returnNo, stored := returnSlip(t, rig)
	if stored.String != "REFUND COPY\nAPPROVED 77" {
		t.Fatalf("return receipt_text = %q", stored.String)
	}
	doc, err := customerReceiptDoc(context.Background(), rig.dp, returnNo, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.PaymentSlip) != 2 || doc.PaymentSlip[0] != "REFUND COPY" || doc.PaymentSlip[1] != "APPROVED 77" {
		t.Fatalf("refund doc.PaymentSlip = %q", doc.PaymentSlip)
	}
}

// A refund whose plugin sends no slip keeps none: the sale's slip never
// leaks onto the refund receipt.
func TestReceiptText_RefundWithoutSlipPrintsNone(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"ref-1"` }, `,"receipt_text":"SALE COPY"`)
	rig.sell(t, `[{"method":"demopay","amount":120}]`)
	rig.refund(t, rig.receiptNo(t, 1))

	returnNo, stored := returnSlip(t, rig)
	if stored.Valid {
		t.Fatalf("return receipt_text = %q, want NULL", stored.String)
	}
	doc, err := customerReceiptDoc(context.Background(), rig.dp, returnNo, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.PaymentSlip) != 0 {
		t.Fatalf("refund doc.PaymentSlip = %q, want none", doc.PaymentSlip)
	}
}

// ut-docs#8596: what really reaches the plugin. The authorize payload carries
// `tip` (minor units, already inside `amount`) when the leg has a tip, and no
// `tip` key at all when it has none (the key feeds the request-id digest).
func TestAuthorizePayload_CarriesTheTip(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(n int) string { return fmt.Sprintf(`"ref-%d"`, n) }, "")
	// One ABC is 120; the tipped leg pays 144 (120 + a 24 tip inside amount).
	if _, err := rig.dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	if rec := postTender(t, rig.mux, `{"payments":[{"method":"demopay","amount":144,"tip":24}]}`); rec.Code != http.StatusOK {
		t.Fatalf("tipped tender: %d %s", rec.Code, rec.Body.String())
	}
	rig.sell(t, `[{"method":"demopay","amount":120}]`)

	got := authorizePayloads(rig.dp)
	if len(got) != 2 {
		t.Fatalf("authorize payloads = %d, want 2: %v", len(got), got)
	}
	if got[0]["amount"] != float64(144) || got[0]["tip"] != float64(24) {
		t.Fatalf("tipped leg payload amount/tip = %v/%v, want 144/24", got[0]["amount"], got[0]["tip"])
	}
	if _, has := got[1]["tip"]; has || got[1]["amount"] != float64(120) {
		t.Fatalf("no-tip leg payload = %v, want amount 120 and no tip key", got[1])
	}
}

// The cashier's own tip entry on the pay screen (tip row: a percent or a
// typed amount, payments.tips_enabled) reaches the card plugin the same way.
func TestAuthorizePayload_PayScreenTipReachesTheCardPlugin(t *testing.T) {
	for _, tc := range []struct {
		form            string
		wantAmount, tip float64
	}{
		{"method=demopay&amount=0&tip_bp=1500", 138, 18}, // 15% of 120
		{"method=demopay&amount=0&tip=7", 127, 7},        // typed amount
	} {
		t.Run(tc.form, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			rig := newRefCardRig(t, func(int) string { return `"ref-1"` }, "")
			if err := rig.dp.Settings.Set(t.Context(), common.KeyTipsEnabled, "1"); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			rec := posPostForm(rig.mux, "/api/pos/tender", tc.form)
			if rec.Code != http.StatusOK {
				t.Fatalf("tender: %d %s", rec.Code, rec.Body.String())
			}
			got := authorizePayloads(rig.dp)
			if len(got) != 1 || got[0]["amount"] != tc.wantAmount || got[0]["tip"] != tc.tip {
				t.Fatalf("authorize payload = %v, want amount %v tip %v", got, tc.wantAmount, tc.tip)
			}
		})
	}
}
