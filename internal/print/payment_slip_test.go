package print

import (
	"bytes"
	"strings"
	"testing"
)

func slipDoc() Doc {
	return Doc{
		StoreName:   "Shop",
		Totals:      []KV{{Label: "TOTAL", Amount: "1.20", Strong: true}},
		Payments:    []KV{{Label: "Card", Amount: "1.20"}},
		PaymentSlip: []string{"MERCHANT COPY", "APPROVED 1234", strings.Repeat("x", Width+8)},
		Footer:      []string{"Thanks"},
	}
}

func TestPaymentSlip_PaperRowsUnderTenderLines(t *testing.T) {
	txt := RenderText(slipDoc())
	iPay := strings.Index(txt, "Card")
	iSlip := strings.Index(txt, "MERCHANT COPY")
	iFoot := strings.Index(txt, "Thanks")
	if iPay < 0 || iSlip < iPay || iFoot < iSlip {
		t.Fatalf("slip not between tender lines and footer:\n%s", txt)
	}
	for _, row := range strings.Split(txt, "\n") {
		if len([]rune(row)) > Width {
			t.Fatalf("row wider than the paper: %q", row)
		}
	}
}

func TestPaymentSlip_EscposPrintsIt(t *testing.T) {
	out := Render(slipDoc())
	if !bytes.Contains(out, []byte("APPROVED 1234")) {
		t.Fatal("printed document lacks the slip")
	}
}

func TestPaymentSlip_ControlBytesNeverReachPrinter(t *testing.T) {
	d := slipDoc()
	d.PaymentSlip = []string{"A\x1bB\x07C"}
	if bytes.Contains(Render(d), []byte{0x07}) {
		t.Fatal("BEL reached the printer")
	}
	if strings.ContainsAny(RenderText(d), "\x1b\x07") {
		t.Fatal("control char in text render")
	}
}

func TestPaymentSlip_AbsentIsByteIdentical(t *testing.T) {
	d := slipDoc()
	d.PaymentSlip = nil
	a := Render(d)
	d.PaymentSlip = []string{}
	if !bytes.Equal(a, Render(d)) {
		t.Fatal("empty slip changed output")
	}
	if strings.Contains(RenderText(d), "MERCHANT") {
		t.Fatal("slip text leaked")
	}
}
