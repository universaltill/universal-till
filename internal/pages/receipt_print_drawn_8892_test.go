package pages

import (
	"context"
	"image"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/internal/print/printtest"
)

// ut-docs#8892, end to end: an Arabic shop's reprint reaches a network printer
// as a picture laid out right to left.
func TestReceiptPrint_ArabicShopIsDrawnRightToLeft(t *testing.T) {
	mux, dp := newPrintAPITestDeps(t)
	seedAllLabelsSale(t, dp)
	pinDefaultLocale(t, "ar")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer func() { _ = conn.Close() }()
		b, _ := io.ReadAll(conn)
		got <- b
	}()
	for k, v := range map[string]string{
		"store.currency": "QAR", "store.locale": "ar",
		"printer.mode": "network", "printer.address": ln.Addr().String(),
	} {
		if err := dp.Settings.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/print/receipt/R-ALL", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("reprint: %d: %s", rec.Code, rec.Body.String())
	}
	var wire []byte
	select {
	case wire = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the printer never received the receipt")
	}
	job, err := printtest.Decode(wire) // fails on any byte of printed text
	if err != nil {
		t.Fatalf("not a drawn job: %v", err)
	}
	img := job.Image
	var rules []int
	for y := range img.Bounds().Dy() {
		black := true
		for x := range img.Bounds().Dx() {
			black = black && img.GrayAt(x, y).Y == 0
		}
		if black {
			rules = append(rules, y)
		}
	}
	if len(rules) < 6 {
		t.Fatalf("rules at %v", rules)
	}
	// The block between the first two rules is the receipt details: they
	// start at the right edge.
	var meta image.Rectangle
	for y := rules[1] + 1; y < rules[2]; y++ {
		for x := range img.Bounds().Dx() {
			if img.GrayAt(x, y).Y == 0 {
				meta = meta.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if meta.Empty() || meta.Max.X < 570 {
		t.Errorf("receipt details end at %d, want the right edge", meta.Max.X)
	}
}

// The builders pass the direction of their labels' language, and the report
// builders stay on the text path until ut-docs#8892 A2.
func TestPrintDocs_DirectionAndReports(t *testing.T) {
	for locale, rtl := range map[string]bool{"ar": true, "fa": true, "en": false, "tr": false} {
		if got := sampleReceiptDoc("Shop", receiptDesign{}, locale).RTL; got != rtl {
			t.Errorf("sample receipt %s: RTL %v", locale, got)
		}
	}
	slip := buildShiftSlipDoc(data.ShiftCloseSlip{}, "متجر", "utf8", false)
	if !slip.TextOnly {
		t.Error("the shift close slip must stay on the text path")
	}
	if string(print.RenderJob(slip)) != string(print.Render(slip)) {
		t.Error("a report with an Arabic shop name was drawn")
	}
}
