package pages

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/internal/settings"
)

// ut-docs#8080 slice 1 (ADR-0204): a test (sandbox) shop prints the
// "TEST - not a real sale" line, top and bottom, on every sale document.

const testShopLine8080 = "TEST - not a real sale"

func setTestShop8080(t *testing.T, dp interface {
	Set(ctx context.Context, key, value string) error
}, v string) {
	t.Helper()
	if err := dp.Set(t.Context(), entitlement.KeyTestShop, v); err != nil {
		t.Fatal(err)
	}
}

func TestTestShopLine_FlagValues(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := t.Context()
	if got := testShopLine(ctx, dp, "en"); got != "" {
		t.Errorf("no row: %q", got)
	}
	for _, v := range []string{"false", "TRUE", "1", ""} {
		setTestShop8080(t, dp.Settings, v)
		if got := testShopLine(ctx, dp, "en"); got != "" {
			t.Errorf("value %q: %q", v, got)
		}
	}
	setTestShop8080(t, dp.Settings, "true")
	if got := testShopLine(ctx, dp, "en"); got != testShopLine8080 {
		t.Errorf("true: %q", got)
	}
	if got := testShopLine(ctx, nil, "en"); got != "" {
		t.Errorf("nil deps: %q", got)
	}
	if got := testShopLine(ctx, dp, "tr"); got == "" {
		t.Error("an uninstalled translation must still fall back to a non-empty line")
	}
}

func TestBuildReceiptDoc_TestShopLineTwice_NormalShopUnchanged(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "s1", "R-8080", "sale", "", 120, 0, 0)
	pinDefaultLocale(t, "en")
	ctx := t.Context()

	realDoc, err := buildReceiptDoc(ctx, dp, "R-8080")
	if err != nil {
		t.Fatal(err)
	}
	if realDoc.TestLine != "" || strings.Contains(print.RenderText(realDoc), "TEST") {
		t.Fatalf("real shop carries a TEST line: %q", realDoc.TestLine)
	}
	setTestShop8080(t, dp.Settings, "false")
	falseDoc, _ := buildReceiptDoc(ctx, dp, "R-8080")
	if !bytes.Equal(print.Render(falseDoc), print.Render(realDoc)) {
		t.Error("flag=false changed the receipt bytes")
	}

	setTestShop8080(t, dp.Settings, "true")
	doc, err := buildReceiptDoc(ctx, dp, "R-8080")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(print.RenderText(doc), testShopLine8080); n != 2 {
		t.Fatalf("RenderText line count = %d", n)
	}
	if n := bytes.Count(print.Render(doc), []byte(testShopLine8080)); n != 2 {
		t.Fatalf("Render line count = %d", n)
	}
	// Only the line differs: numbering and totals are the real shop's.
	doc.TestLine = ""
	if !bytes.Equal(print.Render(doc), print.Render(realDoc)) {
		t.Error("a test shop receipt differs from a real one beyond the TEST line")
	}
}

func TestCustomerReceiptDoc_TestLineInCustomerLocaleAndEncodableFallback(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "s1", "R-8080", "sale", "", 120, 0, 0)
	pinDefaultLocale(t, "en")
	setTestShop8080(t, dp.Settings, "true")
	ctx := t.Context()

	// "tr" is installed (TestMain) but has no translation for the key, so
	// inject a distinct one: the doc must carry the customer's language, not
	// the shop's (en) and not the English fallback.
	const trLine = "TEST - gercek satis degil"
	restore := httpx.SnapshotStateForTests()
	t.Cleanup(restore)
	i18n, err := config.NewI18n("web/locales", "en")
	if err != nil {
		t.Fatal(err)
	}
	i18n.SetOverlays(map[string]map[string]string{"tr": {"test_mode.receipt_line": trLine}})
	httpx.InitI18n(i18n, "en")
	if !httpx.InstalledLocale("tr") || httpx.T("tr", "test_mode.receipt_line") != trLine {
		t.Fatal("fixture: tr overlay not in effect")
	}
	doc, err := customerReceiptDoc(ctx, dp, "R-8080", "tr")
	if err != nil {
		t.Fatal(err)
	}
	if doc.TestLine != trLine {
		t.Errorf("customer locale line = %q, want %q", doc.TestLine, trLine)
	}
	shopDoc, err := customerReceiptDoc(ctx, dp, "R-8080", "")
	if err != nil {
		t.Fatal(err)
	}
	if shopDoc.TestLine != testShopLine8080 {
		t.Errorf("shop locale line = %q, want %q", shopDoc.TestLine, testShopLine8080)
	}

	// Only the TEST line cannot encode: the shop-language doc is returned.
	enDoc := print.Doc{TestLine: "شما", Charset: "cp858"}
	if receiptDocEncodable(enDoc) {
		t.Error("receiptDocEncodable ignores TestLine")
	}
	if !receiptDocEncodable(print.Doc{TestLine: testShopLine8080, Charset: "cp858"}) {
		t.Error("ascii line must encode")
	}
}

func TestVoucherSlipsFromTestShopReceiptCarryNoLine(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedSlipVouchers(t, dp)
	setTestShop8080(t, dp.Settings, "true")
	doc, err := customerReceiptDoc(t.Context(), dp, "R001", "")
	if err != nil {
		t.Fatal(err)
	}
	if doc.TestLine == "" {
		t.Fatal("fixture: receipt lacks the line")
	}
	slips := voucherSlips(doc)
	if len(slips) != 2 {
		t.Fatalf("slips = %d", len(slips))
	}
	for _, s := range slips {
		if bytes.Contains(print.RenderVoucherSlip(s), []byte("TEST")) {
			t.Error("voucher slip inherited the TEST line")
		}
	}
}

func TestPrintReceiptReprint_TestShopVsRealShop(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "s1", "R-8080", "sale", "", 120, 0, 0)
	for _, c := range []struct {
		flag string
		want int
	}{{"", 0}, {"true", 2}} {
		printer := newFakeKitchenPrinter(t)
		setNetworkPrinter(t, dp, printer.addr)
		if c.flag != "" {
			setTestShop8080(t, dp.Settings, c.flag)
		}
		if rec := post5773(mux, "/api/print/receipt/R-8080"); rec.Code != 200 {
			t.Fatalf("reprint %d: %s", rec.Code, rec.Body.String())
		}
		jobs := printer.Settle(1)
		if got := strings.Count(jobs[0], testShopLine8080); got != c.want {
			t.Errorf("flag %q: reprint line count = %d, want %d", c.flag, got, c.want)
		}
	}
}

// S2: a refund receipt auto-prints through printReceiptAsync.
func TestRefundReceiptAutoPrint_TestShopVsRealShop(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "s1", "R-8080", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "s2", "R-8080-RF", "refund", "s1", -120, 0, 0)
	for _, flag := range []string{"false", "true"} {
		setTestShop8080(t, dp.Settings, flag)
		printer := newFakeKitchenPrinter(t)
		setNetworkPrinter(t, dp, printer.addr)
		printReceiptAsync(dp, "R-8080-RF", "u1", "")
		dp.WaitForAsyncWork()
		want := 0
		if flag == "true" {
			want = 2
		}
		if got := strings.Count(printer.Settle(1)[0], testShopLine8080); got != want {
			t.Errorf("flag %s: refund line count = %d, want %d", flag, got, want)
		}
	}
}

func TestShiftXReportPrint_TestShopLine(t *testing.T) {
	for _, flag := range []string{"false", "true"} {
		f := xpFixture(t)
		p := newFakeKitchenPrinter(t)
		setNetworkPrinter(t, f.dp, p.addr)
		setTestShop8080(t, f.dp.Settings, flag)
		if rec := f.post(t, xpPrintPath, url.Values{}, nil, nil); rec.Code != 200 {
			t.Fatalf("%d", rec.Code)
		}
		assertLines8080(t, "shift X "+flag, p.Settle(1)[0], flag)
	}
}

func TestDayXPrintAndPreview_TestShopLine(t *testing.T) {
	for _, flag := range []string{"false", "true"} {
		f := dxFixture(t)
		p := newFakeKitchenPrinter(t)
		setNetworkPrinter(t, f.dp, p.addr)
		setTestShop8080(t, f.dp.Settings, flag)
		if rec := f.post(t, dxPrint, url.Values{}, nil, nil); rec.Code != 200 {
			t.Fatalf("%d", rec.Code)
		}
		assertLines8080(t, "day X print "+flag, p.Settle(1)[0], flag)
		rec := f.post(t, dxView, url.Values{}, nil, nil)
		assertLines8080(t, "day X preview "+flag, rec.Body.String(), flag)
	}
}

func TestShiftCloseSlipPrintAndReprint_TestShopLine(t *testing.T) {
	for _, flag := range []string{"false", "true"} {
		for _, reprint := range []bool{false, true} {
			f, p := shiftSlipFx(t)
			setTestShop8080(t, f.dp.Settings, flag)
			form := url.Values{}
			if reprint {
				form.Set("reprint", "1")
			}
			if rec := f.post(t, slipPrintPath, form, nil, nil); rec.Code != 200 {
				t.Fatalf("%d", rec.Code)
			}
			assertLines8080(t, "close slip "+flag, p.Settle(1)[0], flag)
		}
	}
}

func TestEODCloseAndArchivedReprint_TestShopLine(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newEODAPITestMux(t)
	printer := newFakeKitchenPrinter(t)
	setPrinter5773(t, dp, printer.addr, "Corner Shop")
	setTestShop8080(t, dp.Settings, "true")
	rep, _, err := generateEOD(t.Context(), dp, "system", "", "")
	if err != nil {
		t.Fatal(err)
	}
	assertLines8080(t, "Z close", printer.Settle(1)[0], "true")
	var before string
	if err := dp.Db.QueryRow(`SELECT content_json FROM report_archive ORDER BY rowid DESC LIMIT 1`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(before, "TEST") {
		t.Errorf("archived content_json carries the TEST line: %s", before)
	}
	for _, flag := range []string{"false", "true"} {
		setTestShop8080(t, dp.Settings, flag)
		pr := newFakeKitchenPrinter(t)
		setPrinter5773(t, dp, pr.addr, "Corner Shop")
		if rec := post5773(mux, "/api/reports/eod/print/"+url.PathEscape(rep.To)); rec.Code != 200 {
			t.Fatalf("reprint %d", rec.Code)
		}
		// Slice 2: the Z was closed (and stamped) as a test shop, so its reprint
		// keeps the line whatever today's flag says.
		assertLines8080(t, "Z reprint "+flag, pr.Settle(1)[0], "true")
	}
	var after string
	if err := dp.Db.QueryRow(`SELECT content_json FROM report_archive ORDER BY rowid DESC LIMIT 1`).Scan(&after); err != nil || after != before {
		t.Errorf("content_json changed by reprint: %v", err)
	}
}

func TestTestShop_NonSaleDocumentsNeverCarryLine(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPrintAPITestDeps(t)
	setTestShop8080(t, dp.Settings, "true")
	printer := newFakeKitchenPrinter(t)
	setNetworkPrinter(t, dp, printer.addr)
	if rec := post5773(mux, "/api/print/test"); rec.Code != 200 {
		t.Fatalf("test print %d", rec.Code)
	}
	if strings.Contains(printer.Settle(1)[0], "TEST - not") {
		t.Error("printer test page carries the line")
	}
	mux2, dp2 := newReceiptDesignerTestDeps(t)
	setTestShop8080(t, dp2.Settings, "true")
	p2 := newFakeKitchenPrinter(t)
	setPrinter5773(t, dp2, p2.addr, "Corner Shop")
	if rec := post5773(mux2, "/api/receipt-designer/test"); rec.Code != 200 {
		t.Fatalf("designer %d", rec.Code)
	}
	if strings.Contains(p2.Settle(1)[0], "TEST - not") {
		t.Error("designer sample print carries the line")
	}
}

func TestBuildReceiptDoc_FiscalBlocksIdenticalExceptTestLine(t *testing.T) {
	d := print.Doc{StoreName: "S", Meta: []string{"Receipt R-1", "2026-01-02 10:00", "Operator"},
		Footer: []string{"Thanks"}, Barcode: "R-1", TSEQR: []byte("\x1d\x76\x30TSE-QR-RASTER"),
		TrackingURL: "https://x.example/t/1", Charset: "utf8"}
	plain := print.Render(d)
	if !bytes.Contains(plain, d.TSEQR) {
		t.Fatal("fixture: TSE block not rendered")
	}
	d.TestLine = testShopLine8080
	withLine := print.Render(d)
	const (
		boldOn, boldOff = "\x1bE\x01", "\x1bE\x00"
		alignMid        = "\x1ba\x01"
		alignLeft       = "\x1ba\x00"
	)
	top := boldOn + testShopLine8080 + "\n" + boldOff
	bottom := "\n" + alignMid + boldOn + testShopLine8080 + "\n" + boldOff + alignLeft
	stripped := bytes.Replace(withLine, []byte(bottom), nil, 1)
	stripped = bytes.Replace(stripped, []byte(top), nil, 1)
	if bytes.Count(withLine, []byte(testShopLine8080)) != 2 || bytes.Contains(stripped, []byte(testShopLine8080)) {
		t.Fatal("fixture: the two bold TEST blocks were not both stripped")
	}
	// With exactly the two TEST blocks removed, the fiscal/TSE block, the
	// barcode, the tracking QR and the footer are the real shop's, byte for byte.
	if !bytes.Equal(stripped, plain) {
		t.Errorf("fiscal/TSE block differs beyond the TEST line:\n got %q\nwant %q", stripped, plain)
	}
}

// A settings read that fails prints a real shop's receipt: no line, no error.
func TestTestShopLine_SettingsReadErrorMeansNoLine(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	setTestShop8080(t, dp.Settings, "true")
	if testShopLine(t.Context(), dp, "en") == "" {
		t.Fatal("fixture: flag not read")
	}
	closed := openPagesTestDB(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	broken := &common.Deps{Settings: settings.NewStore(closed)}
	if isTestShop(t.Context(), broken) || testShopLine(t.Context(), broken, "en") != "" {
		t.Error("a failing settings read must give no TEST line")
	}
}

// The Z close of a real shop carries no line (the flag-on case is in
// TestEODCloseAndArchivedReprint_TestShopLine).
func TestEODClose_RealShopNoLine(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	_, dp := newEODAPITestMux(t)
	printer := newFakeKitchenPrinter(t)
	setPrinter5773(t, dp, printer.addr, "Corner Shop")
	setTestShop8080(t, dp.Settings, "false")
	if _, _, err := generateEOD(t.Context(), dp, "system", "", ""); err != nil {
		t.Fatal(err)
	}
	assertLines8080(t, "Z close real shop", printer.Settle(1)[0], "false")
}

// M1: the real tender handler stamps the on-screen/browser-print receipt.
func TestTender_ReceiptHTML_TestShopLine(t *testing.T) {
	// Owner 2026-12-16: the screen receipt is the paper; the test line is a
	// bold row there, top and bottom, as it prints.
	const marker = testShopLine8080 + "</b>"
	for _, c := range []struct {
		flag string
		want int
	}{{"", 0}, {"false", 0}, {"true", 2}} {
		mux, dp := readerRig(t)
		if c.flag != "" {
			setTestShop8080(t, dp.Settings, c.flag)
		}
		scan(t, dp)
		rec := postTender(t, mux, tenderBody(leg("cash", 120, "")))
		if rec.Code != http.StatusOK || countRows(t, dp, "SELECT COUNT(*) FROM sales") != 1 {
			t.Fatalf("flag %q: tender = %d %s", c.flag, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if got := strings.Count(body, marker); got != c.want {
			t.Errorf("flag %q: receipt-test-line count = %d, want %d", c.flag, got, c.want)
		}
		if c.want > 0 && !strings.Contains(body, testShopLine8080) {
			t.Errorf("flag %q: line text missing", c.flag)
		}
	}
}

func assertLines8080(t *testing.T, what, out, flag string) {
	t.Helper()
	want := 0
	if flag == "true" {
		want = 2
	}
	if got := strings.Count(out, testShopLine8080); got != want {
		t.Errorf("%s: line count = %d, want %d\n%q", what, got, want, out)
	}
}

func TestRenderReceipt_TestShopLineScreenAndPrintCopy(t *testing.T) {
	funcs := httpx.FuncsFor("en")
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}
	render := func(cust string, opts ...receiptOpt) string {
		t.Helper()
		out, err := renderReceipt(funcs, "R-1", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "S", receiptDesign{}, "", nil, "", nil, nil, cust, "en", 0, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The older receipt card (renderReceipt without the paper).
	const marker = `data-testid="receipt-test-line"`
	on := render("", withTestShop(true))
	if strings.Count(on, marker) != 2 || !strings.Contains(on, testShopLine8080) {
		t.Fatalf("screen copy: want top+bottom, got %d", strings.Count(on, marker))
	}
	if strings.Index(on, marker) > strings.Index(on, "R-1") {
		t.Error("top line must precede the receipt number")
	}
	if got := strings.Count(render("tr", withTestShop(true)), marker); got != 4 {
		t.Errorf("screen + print copy: %d, want 4", got)
	}
	if render("", withTestShop(false)) != render("") {
		t.Error("withTestShop(false) changed the HTML")
	}
	if strings.Contains(render(""), marker) {
		t.Error("normal shop HTML carries the line")
	}
}

// ut-docs#8080 slice 2: a stored document's own stamp decides its TEST line;
// only a NULL stamp (written before migration 168) follows the current flag.
func TestTestLineFor_StampWinsNullFallsBack(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	pinDefaultLocale(t, "en")
	ctx := t.Context()
	yes, no := true, false
	for _, flag := range []string{"true", "false"} {
		setTestShop8080(t, dp.Settings, flag)
		if got := testLineFor(ctx, dp, &yes, "en"); got != testShopLine8080 {
			t.Errorf("flag %s stamp=1: %q", flag, got)
		}
		if got := testLineFor(ctx, dp, &no, "en"); got != "" {
			t.Errorf("flag %s stamp=0: %q", flag, got)
		}
		want := ""
		if flag == "true" {
			want = testShopLine8080
		}
		if got := testLineFor(ctx, dp, nil, "en"); got != want {
			t.Errorf("flag %s stamp=nil: %q, want %q", flag, got, want)
		}
	}
}

func stampSale8080(t *testing.T, dp *common.Deps, id, v string) {
	t.Helper()
	if _, err := dp.Db.ExecContext(t.Context(), `UPDATE sales SET test_mode = `+v+` WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
}

// A reprint reads the sale's stamp, not today's flag (and a refund slip is the
// same builder). Stamp is set directly: the write side is pinned in
// internal/data (TestInsertSale_StampsTestMode).
func TestReceiptReprint_UsesSaleStamp(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	pinDefaultLocale(t, "en")
	seedReceiptSale(t, dp, "s1", "R-T", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "s2", "R-F", "return", "s1", -120, 0, 0)
	seedReceiptSale(t, dp, "s3", "R-N", "sale", "", 120, 0, 0)
	stampSale8080(t, dp, "s1", "1")
	stampSale8080(t, dp, "s2", "1") // refund slip of a test sale
	for _, c := range []struct{ flag, receipt, want string }{
		{"false", "R-T", testShopLine8080},
		{"false", "R-F", testShopLine8080},
		{"true", "R-N", testShopLine8080}, // NULL follows the flag
		{"false", "R-N", ""},
	} {
		setTestShop8080(t, dp.Settings, c.flag)
		doc, err := buildReceiptDoc(t.Context(), dp, c.receipt)
		if err != nil {
			t.Fatal(err)
		}
		if doc.TestLine != c.want {
			t.Errorf("flag %s %s: TestLine %q, want %q", c.flag, c.receipt, doc.TestLine, c.want)
		}
	}
	stampSale8080(t, dp, "s3", "0")
	setTestShop8080(t, dp.Settings, "true")
	if doc, _ := buildReceiptDoc(t.Context(), dp, "R-N"); doc.TestLine != "" {
		t.Errorf("stamp 0 under flag true carries %q", doc.TestLine)
	}
}

// Z closed as a test shop keeps its line on reprint after the flag flips, and
// a Z closed as a real shop stays line-free after the shop becomes a test shop.
func TestArchivedZReprint_UsesStamp(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, c := range []struct{ closeFlag, reprintFlag, want string }{
		{"true", "false", "true"},
		{"false", "true", "false"},
	} {
		mux, dp := newEODAPITestMux(t)
		printer := newFakeKitchenPrinter(t)
		setPrinter5773(t, dp, printer.addr, "Corner Shop")
		setTestShop8080(t, dp.Settings, c.closeFlag)
		rep, _, err := generateEOD(t.Context(), dp, "system", "", "")
		if err != nil {
			t.Fatal(err)
		}
		printer.Settle(1)
		var tm int
		if err := dp.Db.QueryRow(`SELECT test_mode FROM report_archive ORDER BY rowid DESC LIMIT 1`).Scan(&tm); err != nil {
			t.Fatalf("stamp: %v", err)
		}
		if (tm == 1) != (c.closeFlag == "true") {
			t.Fatalf("close under %s stamped %d", c.closeFlag, tm)
		}
		setTestShop8080(t, dp.Settings, c.reprintFlag)
		pr := newFakeKitchenPrinter(t)
		setPrinter5773(t, dp, pr.addr, "Corner Shop")
		if rec := post5773(mux, "/api/reports/eod/print/"+url.PathEscape(rep.To)); rec.Code != 200 {
			t.Fatalf("reprint %d", rec.Code)
		}
		assertLines8080(t, "Z reprint after "+c.closeFlag+"->"+c.reprintFlag, pr.Settle(1)[0], c.want)
	}
}
