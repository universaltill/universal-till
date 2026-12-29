package print

import (
	"bytes"
	"errors"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/print/printtest"
	"github.com/universaltill/universal-till/internal/print/textraster"
)

func arabicDoc() Doc {
	return Doc{
		RTL:       true,
		StoreName: "سوق المدينة",
		Header:    []string{"شارع الكورنيش، مبنى 12"},
		OrderNo:   "42", OrderLabel: "رقم طلبك",
		Meta: []string{"إيصال R-000123", "31/12/2031 18:30"},
		Lines: []Line{
			{Name: "قهوة عربية 250 جم", Qty: "2", Amount: "ر.ق 25.00"},
			{Name: "Latte (large)", Qty: "3", Amount: "ر.ق 45.00"},
			{Name: "خبز لبناني طازج", Amount: "ر.ق 6.50", Sub: "سعر الوحدة 6.50، ضريبة 0%"},
		},
		Totals:   []KV{{Label: "المجموع الفرعي", Amount: "ر.ق 76.50"}, {Label: "المجموع", Amount: "ر.ق 76.50", Strong: true}},
		Payments: []KV{{Label: "نقدا", Amount: "ر.ق 100.00"}, {Label: "الباقي", Amount: "ر.ق 23.50"}},
		Footer:   []string{"شكرا لزيارتكم!"},
		Barcode:  "R-000123",
	}
}

// persianDoc goes through the same code with no Persian-specific path (AC13).
func persianDoc() Doc {
	return Doc{
		RTL:       true,
		StoreName: "فروشگاه نمونه",
		Header:    []string{"خیابان اصلی، شماره ۱۲"},
		Meta:      []string{"رسید R-000124", "۱۴۱۰/۱۰/۱۰ - ۱۸:۳۰"},
		Lines: []Line{
			{Name: "چای", Qty: "۲", Amount: "۱۲۰٬۰۰۰"},
			{Name: "پنیر، گوشت، ژله", Amount: "۳۵۰٬۰۰۰"},
		},
		Totals:   []KV{{Label: "جمع کل", Amount: "۴۷۰٬۰۰۰", Strong: true}},
		Payments: []KV{{Label: "نقدی", Amount: "۵۰۰٬۰۰۰"}, {Label: "باقی\u200cمانده", Amount: "۳۰٬۰۰۰"}},
		Footer:   []string{"از خرید شما سپاسگزاریم"},
		Barcode:  "R-000124",
	}
}

func decode(t testing.TB, job []byte) *printtest.Job {
	t.Helper()
	j, err := printtest.Decode(job)
	if err != nil {
		t.Fatalf("not a drawn job: %v", err)
	}
	return j
}

// render draws d and fails if it fell back to text.
func render(t testing.TB, d Doc) *printtest.Job {
	t.Helper()
	return decode(t, RenderJob(d))
}

// inkBounds is the box around the black dots of img inside r.
func inkBounds(img *image.Gray, r image.Rectangle) (box image.Rectangle) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if img.GrayAt(x, y).Y == 0 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return box
}

// ruleRows are the dot rows that are black from edge to edge.
func ruleRows(img *image.Gray) (ys []int) {
	for y := range img.Bounds().Dy() {
		row := img.Pix[y*img.Stride:][:img.Bounds().Dx()]
		if bytes.Count(row, []byte{0}) == len(row) {
			ys = append(ys, y)
		}
	}
	return ys
}

// afterRules is the picture below the third rule: a Doc with only totals has
// nothing else there.
func afterRules(t testing.TB, d Doc) (*image.Gray, image.Rectangle) {
	t.Helper()
	img := render(t, d).Image
	rules := ruleRows(img)
	if len(rules) < 6 {
		t.Fatalf("rules at %v", rules)
	}
	r := img.Bounds()
	r.Min.Y = rules[len(rules)-1] + 1
	return img, r
}

// AC7: the label ends at the right edge, the amount starts at the left edge.
func TestDrawn_RTLSides(t *testing.T) {
	for _, label := range []string{"المجموع", "جمع کل"} {
		img, r := afterRules(t, Doc{RTL: true, Totals: []KV{{Label: label, Amount: "QAR 76.50", Strong: true}}})
		all := inkBounds(img, r)
		if all.Max.X < 572 || all.Min.X > 4 {
			t.Errorf("%s: ink spans %d..%d", label, all.Min.X, all.Max.X)
		}
		left := inkBounds(img, image.Rect(0, r.Min.Y, 288, r.Max.Y))
		right := inkBounds(img, image.Rect(288, r.Min.Y, 576, r.Max.Y))
		if left.Max.X > 200 || right.Min.X < 380 {
			t.Errorf("%s: amount ends at %d, label starts at %d", label, left.Max.X, right.Min.X)
		}
	}
}

// AC7: item lines too, and header and footer centred.
func TestDrawn_CentredAndLineSides(t *testing.T) {
	img := render(t, Doc{RTL: true, Header: []string{"شارع الكورنيش"}}).Image
	rules := ruleRows(img)
	head := inkBounds(img, image.Rect(0, 0, 576, rules[0]))
	if d := head.Min.X - (576 - head.Max.X); d < -4 || d > 4 {
		t.Errorf("header off centre: %d..%d", head.Min.X, head.Max.X)
	}
	img = render(t, Doc{RTL: true, Footer: []string{"شكرا لزيارتكم!"}}).Image
	rules = ruleRows(img)
	foot := inkBounds(img, image.Rect(0, rules[len(rules)-1]+1, 576, img.Bounds().Dy()))
	if d := foot.Min.X - (576 - foot.Max.X); foot.Empty() || d < -4 || d > 4 {
		t.Errorf("footer off centre: %d..%d", foot.Min.X, foot.Max.X)
	}
	img = render(t, Doc{RTL: true, Lines: []Line{{Name: "خبز لبناني", Amount: "6.50"}}}).Image
	rules = ruleRows(img)
	line := inkBounds(img, image.Rect(0, rules[3]+1, 576, rules[4]))
	if line.Min.X > 4 || line.Max.X < 572 {
		t.Errorf("line spans %d..%d", line.Min.X, line.Max.X)
	}
}

// AC8: an English receipt with one Arabic name keeps the left-to-right layout.
func TestDrawn_EnglishWithArabicItem(t *testing.T) {
	img := render(t, Doc{Lines: []Line{{Name: "قهوة", Amount: "6.50"}}}).Image
	rules := ruleRows(img)
	row := image.Rect(0, rules[3]+1, 576, rules[4])
	all := inkBounds(img, row)
	if all.Min.X > 4 || all.Max.X < 572 {
		t.Errorf("line spans %d..%d", all.Min.X, all.Max.X)
	}
	if left := inkBounds(img, image.Rect(0, row.Min.Y, 288, row.Max.Y)); left.Empty() || left.Max.X > 100 {
		t.Errorf("name not at the left: %v", left)
	}
}

// AC9: a long name wraps, stays on the paper, the amount stays on row 1.
func TestDrawn_LongName(t *testing.T) {
	name := "قهوة عربية محمصة طازجة مع الهيل والزعفران في علبة هدية فاخرة جدا"
	if n := len([]rune(name)); n < 60 {
		t.Fatal("name too short", n)
	}
	img := render(t, Doc{RTL: true, Lines: []Line{{Name: name, Amount: "99.00"}}}).Image
	rules := ruleRows(img)
	body := image.Rect(0, rules[3]+1, 576, rules[4])
	if body.Dy() < 2*36 {
		t.Fatalf("did not wrap: %d dot rows", body.Dy())
	}
	first := inkBounds(img, image.Rect(0, body.Min.Y, 70, body.Min.Y+32))
	if first.Empty() {
		t.Error("amount not on the first row")
	}
	if rest := inkBounds(img, image.Rect(0, body.Min.Y+40, 70, body.Max.Y)); !rest.Empty() {
		t.Errorf("label ran into the amount column: %v", rest)
	}
}

// amountCell is the picture of the amount column of a one-line receipt.
func amountCell(t *testing.T, name string) []byte {
	t.Helper()
	img := render(t, Doc{RTL: true, Lines: []Line{{Name: name, Qty: "2", Amount: "ر.ق 25.00"}}}).Image
	rules := ruleRows(img)
	var out []byte
	for y := rules[3] + 1; y < rules[3]+37; y++ {
		out = append(out, img.Pix[y*img.Stride:][:100]...)
	}
	return out
}

// AC10: nothing in a name can change the amount.
func TestDrawn_NameCannotTouchAmount(t *testing.T) {
	want := amountCell(t, "قهوة")
	for _, name := range []string{"قهوة\u202e999.99", "\u2069\u2069قهوة 999", "\u2067999 قهوة", "قهوة \u200f-1,000 123"} {
		if !bytes.Equal(amountCell(t, name), want) {
			t.Errorf("%q changed the amount cell", name)
		}
	}
}

func TestBalanceIsolates(t *testing.T) {
	for in, want := range map[string]string{
		"abc": "abc", "\u2067x": "x", "x\u2069": "x", "\u2069a\u2066b\u2069\u2068": "a\u2066b\u2069", "\u2066\u2067a\u2069": "\u2067a\u2069",
	} {
		if got := balanceIsolates(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// AC3.
func TestNeedsDrawing(t *testing.T) {
	for _, s := range []string{"Total", "Köşe Dükkânı İ ş ğ", "Ελληνικά", "Кофе", "€ £ ₺", "😀 ☕", "אבג", "漢字", "\u200e\u200f\u061c\u2067\u2069\u200c\u200d", "\ufeffImported name", "\u05ff\u0700\u074f\u0780\u089f\u0900\ufb4f\ufe00\ufe6f\uff00", ""} {
		if needsDrawing(Doc{StoreName: s}) {
			t.Errorf("%q must stay on the text path", s)
		}
	}
	for _, r := range []rune{0x0600, 0x06ff, 0x0750, 0x077f, 0x08a0, 0x08ff, 0xfb50, 0xfdff, 0xfe70, 0xfefc, 'ق', '۵', '٥'} {
		if !needsDrawing(Doc{StoreName: "a" + string(r)}) {
			t.Errorf("U+%04X must be drawn", r)
		}
	}
	const a = "ق"
	fields := map[string]Doc{
		"StoreName": {StoreName: a}, "Header": {Header: []string{a}}, "Meta": {Meta: []string{a}},
		"OrderNo": {OrderNo: a}, "OrderLabel": {OrderNo: "1", OrderLabel: a}, "TestLine": {TestLine: a},
		"Name": {Lines: []Line{{Name: a}}}, "Qty": {Lines: []Line{{Qty: a}}}, "LineAmount": {Lines: []Line{{Amount: a}}}, "Sub": {Lines: []Line{{Sub: a}}},
		"Total": {Totals: []KV{{Label: a}}}, "TotalAmount": {Totals: []KV{{Amount: a}}}, "Payment": {Payments: []KV{{Label: a}}},
		"PaymentSlip": {PaymentSlip: []string{a}}, "Footer": {Footer: []string{a}}, "Heading": {VoucherHeading: a, Vouchers: []VoucherBlock{{}}},
		"Voucher": {Vouchers: []VoucherBlock{{Holder: a}}}, "Void": {Vouchers: []VoucherBlock{{Void: a}}},
		"Caption": {TrackingCaption: a, TrackingQR: []byte{1}},
	}
	for name, d := range fields {
		if !needsDrawing(d) {
			t.Errorf("%s not looked at", name)
		}
		d.TextOnly = true
		if needsDrawing(d) {
			t.Errorf("%s: TextOnly must keep the text path", name)
		}
	}
	if needsDrawing(Doc{Barcode: a, TrackingURL: a, VoucherSlipText: []string{a}}) {
		t.Error("unprinted fields must not trigger")
	}
}

// AC15: band sizes, init first, cut last, native commands as Render sends them.
func TestDrawn_Commands(t *testing.T) {
	d := arabicDoc()
	d.KickDrawer, d.DrawerPin, d.Charset = true, 5, "cp858"
	d.Logo, d.TSEQR, d.TrackingQR = golden8892Raster(0xf0), golden8892Raster(0xaa), golden8892Raster(0x55)
	d.TrackingCaption = "تتبع طلبك"
	job := RenderJob(d)
	j := decode(t, job)
	names := []string{}
	for _, c := range j.Commands {
		names = append(names, c.Name)
	}
	if names[0] != "init" || names[1] != "codepage" || names[2] != "drawer" || names[len(names)-1] != "cut" {
		t.Errorf("commands %v", names)
	}
	if !bytes.HasSuffix(job, cmdFeedCut) || !bytes.Contains(job, DrawerKickBytes(5)) {
		t.Error("cut or drawer kick changed")
	}
	for _, raster := range [][]byte{d.Logo, d.TSEQR, d.TrackingQR} {
		if !bytes.Contains(job, raster) {
			t.Error("a native raster block is missing")
		}
	}
	var want bytes.Buffer
	barcode(&want, d.Barcode)
	if !bytes.Contains(job, want.Bytes()) || !bytes.Contains(Render(d), want.Bytes()) {
		t.Error("barcode bytes differ from Render's")
	}
	bands := 0
	for _, c := range j.Commands {
		if c.Name == "raster" && c.WidthBytes == 72 {
			bands++
			if c.Height > 120 || c.Height == 0 || !bytes.HasPrefix(c.Raw, []byte{0x1d, 0x76, 0x30, 0x00, 0x48, 0x00}) {
				t.Errorf("band of %d rows", c.Height)
			}
		}
	}
	if bands < 3 {
		t.Errorf("%d bands", bands)
	}
	// No line feed between two bands: it would leave a white gap.
	for i := 2; i < len(j.Commands); i++ {
		a, lf, b := j.Commands[i-2], j.Commands[i-1], j.Commands[i]
		if lf.Name == "lf" && a.WidthBytes == 72 && b.WidthBytes == 72 {
			t.Error("line feed between bands")
		}
	}
}

func TestRasterBands_CutOnWhiteRows(t *testing.T) {
	c := textraster.NewCanvas(576)
	c.Advance(300)
	c.Fill(0, 0, 8, 100)
	c.Fill(0, 101, 8, 150) // row 100 is white
	var b bytes.Buffer
	rasterBands(&b, c)
	var heights []int
	for _, cmd := range decode(t, b.Bytes()).Commands {
		heights = append(heights, cmd.Height)
	}
	if !slices.Equal(heights, []int{101, 120, 79}) {
		t.Errorf("band heights %v", heights)
	}
}

// AC11: any drawing failure gives today's text bytes and one log line without
// the receipt's words.
func TestRenderJob_FallsBackToText(t *testing.T) {
	d := arabicDoc()
	tall := arabicDoc()
	for range 600 {
		tall.Lines = append(tall.Lines, Line{Name: "قهوة", Amount: "1.00"})
	}
	defer func() { newEngine = textraster.New }()
	for name, c := range map[string]struct {
		engine func() (*textraster.Engine, error)
		doc    Doc
	}{
		"font error": {func() (*textraster.Engine, error) { return nil, errors.New("bad font") }, d},
		"panic":      {func() (*textraster.Engine, error) { panic("سوق المدينة") }, d},
		"too tall":   {textraster.New, tall},
	} {
		newEngine = c.engine
		var logged bytes.Buffer
		restore := logging.CaptureForTest(&logged)
		job := RenderJob(c.doc)
		restore()
		if !bytes.Equal(job, Render(c.doc)) {
			t.Errorf("%s: not the text path bytes", name)
		}
		if strings.Count(logged.String(), "[WARN] print:") != 1 {
			t.Errorf("%s: log %q", name, logged.String())
		}
		if strings.ContainsFunc(logged.String(), isArabic) {
			t.Errorf("%s: receipt text in the log: %q", name, logged.String())
		}
	}
}

// longDoc is the 40-line receipt of AC16 and AC17.
func longDoc() Doc {
	d := arabicDoc()
	d.Lines = nil
	names := []string{"قهوة عربية 250 جم", "Latte (large)", "چای، پنیر، گوشت، ژله", "خبز لبناني طازج"}
	for i := range 40 {
		d.Lines = append(d.Lines, Line{Name: names[i%4], Qty: "2", Amount: "ر.ق 12.50"})
	}
	return d
}

// AC16 and AC17. The guard is against a tenfold slowdown, not a stopwatch: the
// fastest of 20 renders does not depend on what else the machine is doing, and
// the allocation count does not depend on the machine at all.
func TestDrawn_JobSizeAndCost(t *testing.T) {
	d := longDoc()
	fastest := time.Hour
	var job []byte
	for range 20 {
		start := time.Now()
		job = RenderJob(d)
		fastest = min(fastest, time.Since(start))
	}
	decode(t, job)
	if len(job) >= 200_000 {
		t.Errorf("job is %d bytes", len(job))
	}
	if raceEnabled {
		return
	}
	allocs := testing.AllocsPerRun(3, func() { RenderJob(d) })
	t.Logf("40 lines: %d bytes, fastest %v, %.0f allocations", len(job), fastest, allocs)
	if fastest > 500*time.Millisecond {
		t.Errorf("fastest render %v", fastest)
	}
	if allocs > 100_000 {
		t.Errorf("%.0f allocations per render", allocs)
	}
}

func BenchmarkRenderJob40Lines(b *testing.B) {
	d := longDoc()
	b.ReportAllocs()
	for b.Loop() {
		RenderJob(d)
	}
}

// Receipt and kitchen prints run at the same time (run with -race).
func TestRenderJob_Concurrent(t *testing.T) {
	want := RenderJob(arabicDoc())
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !bytes.Equal(RenderJob(arabicDoc()), want) {
				t.Error("concurrent render differs")
			}
		}()
	}
	wg.Wait()
}

// Every block of a Doc, right to left and left to right, still draws.
func TestDrawn_EverySection(t *testing.T) {
	for _, rtl := range []bool{true, false} {
		d := golden8892Doc("en", "utf8")
		d.RTL = rtl
		d.Lines = append(d.Lines, Line{Name: "قهوة", Amount: "1.00"})
		d.Meta = append(d.Meta, "----", strings.Repeat("aB3+/x9Q", 12))
		d.Vouchers = append(d.Vouchers, VoucherBlock{Label: "قسيمة هدية", Amount: "10.00", Code: strings.Repeat("Z9", 40)})
		render(t, d)
	}
}

// UT_PRINT_PNG_DIR=/some/dir go test -run SamplePNG writes the sample
// receipts, decoded from the job bytes (AC4, AC14).
func TestDrawn_SamplePNG(t *testing.T) {
	dir := os.Getenv("UT_PRINT_PNG_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	mixed := Doc{
		StoreName: "Corner Shop", Meta: []string{"Receipt R-000125", "31/12/2031 18:30"},
		Lines:   []Line{{Name: "Filter coffee 250 g", Qty: "2", Amount: "QAR 18.00"}, {Name: "قهوة عربية 250 جم", Qty: "2", Amount: "QAR 25.00"}},
		Totals:  []KV{{Label: "TOTAL", Amount: "QAR 43.00", Strong: true}},
		Footer:  []string{"Thank you for your visit!"},
		Barcode: "R-000125",
	}
	for name, d := range map[string]Doc{"receipt-ar": arabicDoc(), "receipt-fa": persianDoc(), "receipt-en-arabic-item": mixed} {
		if err := render(t, d).WritePNG(filepath.Join(dir, name+".png")); err != nil {
			t.Fatal(err)
		}
	}
}

// An amount is already in left-to-right paper order (FormatMoneyPaper): an
// Arabic currency sign written before the number stays left of it, as on the
// text path. Plain bidi would swap the two.
func TestDrawn_AmountKeepsPaperOrder(t *testing.T) {
	cell := func(amount string, cols int) []byte {
		img, r := afterRules(t, Doc{RTL: true, Totals: []KV{{Label: "المجموع", Amount: amount}}})
		var out []byte
		for y := r.Min.Y; y < r.Min.Y+36; y++ {
			out = append(out, img.Pix[y*img.Stride:][:cols]...)
		}
		return out
	}
	for _, sign := range []string{"ر.ق", "د.إ", "-ر.ق"} {
		if !bytes.Equal(cell(sign+" 25.00", 30), cell(sign, 30)) {
			t.Errorf("%q: the sign is not left of the number", sign)
		}
	}
}
