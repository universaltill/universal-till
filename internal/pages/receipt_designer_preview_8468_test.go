package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Tester round 3 (2026-12-16, card #8468): the receipt on screen after a sale
// has an "Order" block (label + big number) under the shop name, and its shop
// name and total are bold; the designer preview had neither, so the two were
// not the same receipt. The sample now carries an order number and the
// preview draws the paper's bold rows in bold.
func TestDesignerPreview_OrderBlockAndBold_8468(t *testing.T) {
	initPagesI18n(t)
	rd := receiptDesign{ShowTax: true}
	doc := sampleReceiptDoc("Corner Shop", rd, "en")
	if doc.OrderNo == "" || doc.OrderLabel == "" {
		t.Fatalf("sample has no order block: no=%q label=%q", doc.OrderNo, doc.OrderLabel)
	}
	text := designerPreview("Corner Shop", rd, "en")
	if !strings.Contains(text, doc.OrderLabel) || !strings.Contains(text, doc.OrderNo) {
		t.Fatalf("preview text lacks the order block:\n%s", text)
	}
	h := string(designerPreviewHTML("Corner Shop", rd, "en"))
	for _, want := range []string{"Corner Shop</b>", doc.OrderNo + "</b>", "£6.96</b>"} {
		if !strings.Contains(h, want) {
			t.Errorf("preview HTML lacks bold %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "<b>") && strings.Count(h, "<b>") != strings.Count(h, "</b>") {
		t.Error("unbalanced <b>")
	}
	// The markup only adds bold: the text a reader sees is the plain preview.
	plain := strings.NewReplacer("<b>", "", "</b>", "", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&#39;", "'", "&#34;", `"`).Replace(h)
	if plain != text {
		t.Fatalf("HTML preview text != plain preview\n%s\n---\n%s", plain, text)
	}
	// A shop name is text, never markup.
	if h2 := string(designerPreviewHTML("<i>x</i>", rd, "en")); strings.Contains(h2, "<i>") {
		t.Fatal("shop name not escaped")
	}
}

func TestDesignerPreviewEndpoint_ServesBoldHTML_8468(t *testing.T) {
	initPagesI18n(t)
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReceiptDesignerTestDeps(t)
	req := httptest.NewRequest(http.MethodPost, "/api/receipt-designer/preview", strings.NewReader(url.Values{"show_tax": {"on"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "</b>") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("code %d type %q body %s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
}
