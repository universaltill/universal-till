package print

import (
	"bytes"
	"image"
	"sync"
	"testing"
)

// Tests added by the Tester of ut-docs#8892 (slice A1). Each one was red
// against a deliberate break of drawn.go that the first test set let through;
// the break is named above the test.

// lineBody is the picture between the rules around the sale lines of a Doc
// that has nothing but lines.
func lineBody(t *testing.T, d Doc) (*image.Gray, image.Rectangle) {
	t.Helper()
	img := render(t, d).Image
	rules := ruleRows(img)
	if len(rules) < 6 {
		t.Fatalf("rules at %v", rules)
	}
	return img, image.Rect(0, rules[3]+1, 576, rules[4])
}

func pixels(img *image.Gray, r image.Rectangle) []byte {
	var out []byte
	for y := r.Min.Y; y < r.Max.Y; y++ {
		out = append(out, img.Pix[y*img.Stride+r.Min.X:y*img.Stride+r.Max.X]...)
	}
	return out
}

// Break: every drawn job laid out right to left (rtl: true). AC8 says an
// English receipt with an Arabic item name is not mirrored: the short name is
// at the left edge and the wide amount at the right edge.
func TestDrawn_EnglishWithArabicItemIsNotMirrored(t *testing.T) {
	img, row := lineBody(t, Doc{Lines: []Line{{Name: "قهوة", Amount: "QAR 1,234.50"}}})
	left := inkBounds(img, image.Rect(0, row.Min.Y, 288, row.Max.Y))
	right := inkBounds(img, image.Rect(288, row.Min.Y, 576, row.Max.Y))
	if left.Empty() || left.Min.X > 4 || left.Dx() > 80 {
		t.Errorf("the name is not the narrow cell at the left edge: %v", left)
	}
	if right.Empty() || right.Max.X < 572 || right.Dx() < 120 {
		t.Errorf("the amount is not the wide cell at the right edge: %v", right)
	}
}

// Break: the label wraps in the full paper width (room = paper), so its first
// row is drawn over the amount. AC9/R4: label and amount never share dots.
func TestDrawn_LongNameKeepsClearOfAmount(t *testing.T) {
	name := "قهوة عربية محمصة طازجة مع الهيل والزعفران في علبة هدية فاخرة جدا"
	for _, rtl := range []bool{true, false} {
		short, srow := lineBody(t, Doc{RTL: rtl, Lines: []Line{{Name: "ق", Amount: "QAR 99.00"}}})
		half := image.Rect(0, srow.Min.Y, 288, srow.Min.Y+36)
		if !rtl {
			half = image.Rect(288, srow.Min.Y, 576, srow.Min.Y+36)
		}
		amount := inkBounds(short, half)
		img, row := lineBody(t, Doc{RTL: rtl, Lines: []Line{{Name: name, Amount: "QAR 99.00"}}})
		// The amount cell and the gap beside it hold the amount's ink only.
		cell := image.Rect(amount.Min.X, row.Min.Y, amount.Max.X+drawnCellGap-2, row.Min.Y+36)
		want := image.Rect(amount.Min.X, srow.Min.Y, amount.Max.X+drawnCellGap-2, srow.Min.Y+36)
		if !rtl {
			cell.Min.X, cell.Max.X = amount.Min.X-drawnCellGap+2, amount.Max.X
			want.Min.X, want.Max.X = cell.Min.X, cell.Max.X
		}
		if !bytes.Equal(pixels(img, cell), pixels(short, want)) {
			t.Errorf("rtl %v: the long name is drawn into the amount cell", rtl)
		}
	}
}

// labelRow is the first row of a one-line receipt without its amount cell.
func labelRow(t *testing.T, rtl bool, l Line) []byte {
	t.Helper()
	l.Amount = "9.00"
	// The second line keeps the job drawn when l itself has no Arabic.
	img, row := lineBody(t, Doc{RTL: rtl, Lines: []Line{l, {Name: "ق"}}})
	r := image.Rect(100, row.Min.Y, 576, row.Min.Y+36)
	if !rtl {
		r = image.Rect(0, row.Min.Y, 476, row.Min.Y+36)
	}
	return pixels(img, r)
}

// Break: paperDoc not called in the drawn path. ut-docs#5847: a bidi override
// or a control character in a name is printed as a space, so it cannot turn
// the text after it around.
func TestDrawn_NameIsSanitisedBeforeLayout(t *testing.T) {
	for _, rtl := range []bool{true, false} {
		want := labelRow(t, rtl, Line{Name: "قهوة ABC 123"})
		for _, name := range []string{"قهوة\u202eABC 123", "قهوة\u202dABC 123", "قهوة\tABC\n123", "قهوة\u2029ABC\u2028123"} {
			if !bytes.Equal(labelRow(t, rtl, Line{Name: name}), want) {
				t.Errorf("rtl %v: %q is not drawn like its sanitised form", rtl, name)
			}
		}
	}
}

// lastWord is the width in dots of the word at the right end of a label row
// (476 dots wide, as labelRow returns it): ink columns up to the first gap of
// five white columns. Glyphs land on fractions of a dot, so words are compared
// by width, not dot for dot.
func lastWord(row []byte) int {
	const w = 476
	inked := func(x int) bool {
		for y := range len(row) / w {
			if row[y*w+x] == 0 {
				return true
			}
		}
		return false
	}
	end := w - 1
	for end >= 0 && !inked(end) {
		end--
	}
	start, gap := end, 0
	for x := end; x >= 0 && gap < 5; x-- {
		if inked(x) {
			start, gap = x, 0
		} else {
			gap++
		}
	}
	return end - start + 1
}

// Break: quantity and name joined without isolates. On a right-to-left
// receipt the quantity is at the right edge whatever the name starts with:
// the last word at the right is the quantity's unit, not a word of the name.
func TestDrawn_QuantityStaysAtTheStartEdge(t *testing.T) {
	want := lastWord(labelRow(t, true, Line{Qty: "0.350 kg", Name: "قهوة"}))
	if want < 15 || want > 40 {
		t.Fatalf("the unit is %d dots wide", want)
	}
	for _, name := range []string{"Extra-large", "Sparkling 330ml", "Extra-large (cold)"} {
		if got := lastWord(labelRow(t, true, Line{Qty: "0.350 kg", Name: name})); got < want-2 || got > want+2 {
			t.Errorf("%q: the word at the right edge is %d dots wide, the unit is %d", name, got, want)
		}
	}
}

// Break: a name's stray isolate characters kept. A name cannot close the
// isolate put around it: it is drawn like the same name without them.
func TestDrawn_StrayIsolateInNameChangesNothing(t *testing.T) {
	for _, rtl := range []bool{true, false} {
		want := labelRow(t, rtl, Line{Qty: "2", Name: "5 Latte قهوة"})
		for _, name := range []string{"\u20695 Latte قهوة", "5 Latte قهوة\u2067", "\u2069\u20695 Latte\u2066 قهوة"} {
			if !bytes.Equal(labelRow(t, rtl, Line{Qty: "2", Name: name}), want) {
				t.Errorf("rtl %v: %q is not drawn like the clean name", rtl, name)
			}
		}
	}
}

// Two different jobs drawn at the same time give the bytes they give alone
// (run with -race): the parsed fonts are shared, the faces and shaper are not.
func TestRenderJob_ConcurrentDifferentJobs(t *testing.T) {
	docs := []Doc{arabicDoc(), persianDoc(), longDoc(), golden8892Doc("en", "utf8")}
	docs[3].StoreName = "سوق"
	want := make([][]byte, len(docs))
	for i, d := range docs {
		want[i] = RenderJob(d)
	}
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 6 {
				k := (g + i) % len(docs)
				if !bytes.Equal(RenderJob(docs[k]), want[k]) {
					t.Errorf("job %d differs when drawn beside others", k)
				}
			}
		}()
	}
	wg.Wait()
}

func inkCount(img *image.Gray) (n int) {
	for _, v := range img.Pix {
		if v == 0 {
			n++
		}
	}
	return n
}

// Break: a section left out of the drawn layout (the Sub row, the payments).
// Every text field Render prints leaves ink on the drawn receipt.
func TestDrawn_EveryFieldLeavesInk(t *testing.T) {
	full := func() Doc {
		d := golden8892Doc("en", "utf8")
		d.RTL = true
		d.StoreName = "سوق المدينة"
		d.Lines[0].Sub = "سعر الوحدة 4.50"
		return d
	}
	all := inkCount(render(t, full()).Image)
	for name, clear := range map[string]func(d *Doc){
		"StoreName": func(d *Doc) { d.StoreName = "ق" }, "Header": func(d *Doc) { d.Header = nil },
		"TestLine": func(d *Doc) { d.TestLine = "" }, "OrderLabel": func(d *Doc) { d.OrderLabel = "" },
		"OrderNo": func(d *Doc) { d.OrderNo = "" }, "Meta": func(d *Doc) { d.Meta = d.Meta[:1] },
		"Line.Name": func(d *Doc) { d.Lines[0].Name = "" }, "Line.Qty": func(d *Doc) { d.Lines[0].Qty = "" },
		"Line.Amount": func(d *Doc) { d.Lines[0].Amount = "" }, "Line.Sub": func(d *Doc) { d.Lines[0].Sub = "" },
		"Line.Sub (2nd)": func(d *Doc) { d.Lines[1].Sub = "" },
		"Total.Label":    func(d *Doc) { d.Totals[1].Label = "" }, "Total.Amount": func(d *Doc) { d.Totals[1].Amount = "" },
		"Payments": func(d *Doc) { d.Payments = d.Payments[:1] }, "Payment.Amount": func(d *Doc) { d.Payments[1].Amount = "" },
		"PaymentSlip": func(d *Doc) { d.PaymentSlip = nil }, "VoucherHeading": func(d *Doc) { d.VoucherHeading = "" },
		"Voucher.Label": func(d *Doc) { d.Vouchers[0].Label = "" }, "Voucher.Amount": func(d *Doc) { d.Vouchers[0].Amount = "" },
		"Voucher.Holder": func(d *Doc) { d.Vouchers[0].Holder = "" }, "Voucher.Balance": func(d *Doc) { d.Vouchers[0].Balance = "" },
		"Voucher.BalanceLabel":  func(d *Doc) { d.Vouchers[0].BalanceLabel = "" },
		"Voucher.BalanceAmount": func(d *Doc) { d.Vouchers[0].BalanceLabel, d.Vouchers[0].BalanceAmount = "", "" },
		"Voucher.Void":          func(d *Doc) { d.Vouchers[1].Void = "" }, "Voucher.Code (void)": func(d *Doc) { d.Vouchers[1].Code = "" },
		"TrackingCaption": func(d *Doc) { d.TrackingCaption = "" }, "Footer": func(d *Doc) { d.Footer = nil },
	} {
		d := full()
		clear(&d)
		if got := inkCount(render(t, d).Image); got >= all {
			t.Errorf("%s leaves no ink: %d dots without it, %d with it", name, got, all)
		}
	}
}

// Break: the TOTAL row drawn in the regular weight.
func TestDrawn_StrongTotalIsBold(t *testing.T) {
	count := func(strong bool) (n int) {
		img, r := afterRules(t, Doc{RTL: true, Totals: []KV{{Label: "المجموع", Amount: "QAR 76.50", Strong: strong}}})
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				if img.GrayAt(x, y).Y == 0 {
					n++
				}
			}
		}
		return n
	}
	if regular, bold := count(false), count(true); bold < regular*11/10 {
		t.Errorf("strong total has %d dots of ink, a plain one %d", bold, regular)
	}
}

// Break: an Arabic label laid out with a left-to-right base. On a
// right-to-left receipt a name that starts in Arabic starts at the right edge,
// also when Latin words follow.
func TestDrawn_ArabicNameStartsAtTheRightEdge(t *testing.T) {
	want := lastWord(labelRow(t, true, Line{Name: "قهوة"}))
	for _, name := range []string{"قهوة Extra-large", "قهوة Sparkling 250 g", "قهوة (Arabica) 12"} {
		if got := lastWord(labelRow(t, true, Line{Name: name})); got < want-2 || got > want+2 {
			t.Errorf("%q: the word at the right edge is %d dots wide, the first word is %d", name, got, want)
		}
	}
}
