package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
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
