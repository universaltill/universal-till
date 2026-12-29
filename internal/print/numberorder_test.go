package print

import (
	"bytes"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/print/textraster"
	"github.com/universaltill/universal-till/internal/print/textraster/bidilevel"
)

// onPaper is s as it stands on the paper, read from the left edge: the levels
// of the real bidi code, reordered character by character (UAX #9 rule L2),
// invisible characters removed.
func onPaper(t *testing.T, s string, base textraster.Base) string {
	t.Helper()
	text := []rune(s)
	p, err := bidilevel.Resolve(text, int8(base))
	if err != nil {
		t.Fatal(err)
	}
	levels := p.Levels(nil)
	for l := int8(10); l > 0; l-- {
		for i := 0; i < len(text); i++ {
			j := i
			for j < len(text) && levels[j] >= l {
				j++
			}
			for a, b := i, j-1; a < b; a, b = a+1, b-1 {
				text[a], text[b] = text[b], text[a]
				levels[a], levels[b] = levels[b], levels[a]
			}
			i = max(i, j)
		}
	}
	return strings.Map(func(r rune) rune {
		if r == lrm || r == rlm {
			return -1
		}
		return r
	}, string(text))
}

// A value in an Arabic line stands on the paper as it was typed.
func TestKeepNumberOrder_ValuesReadAsTyped(t *testing.T) {
	for _, value := range []string{
		"+974 4444 1234", "(+974) 4444 1234", "+974 (0) 4444 1234", "00974-4444-1234", "4444 1234",
		"2026-08-15 10:31", "2026-08-15", "15/08/2026 10:31", "10:31", "1,234.50", "2026-000123",
		"-5.00", "-QAR 5.00", "QAR -5.00", "£4.50", "#42",
		"QA58 DOHB 0000 1234 5678 90AB CDEF", "58QA-0000-12",
		"https://example.com/a?b=1", "https://example.com/", "www.example.com",
		"info@example.com", "123@example.com", "@shopqa", "TSE: SIG==", "250g", "7UP Latte",
		"۰۲۱ ۴۴۴۴ ۱۲۳۴", "۱۴۰۵-۰۵-۲۴ ۱۰:۳۱", // Persian digits
		"+٩٧٤ ٤٤٤٤ ١٢٣٤", "٢٠٢٦-٠٨-١٥ ١٠:٣١", // Arabic-Indic digits
	} {
		for _, line := range []string{"هاتف: " + value, "هاتف: " + value + " قطر", value + " هاتف"} {
			got := onPaper(t, keepNumberOrder(line), textraster.BaseRTL)
			if !strings.Contains(got, value) {
				t.Errorf("%q in an Arabic line prints %q", value, got)
			}
		}
	}
}

// The Unicode rules stay in charge of everything else.
func TestKeepNumberOrder_LeavesTheRestAlone(t *testing.T) {
	for _, s := range []string{
		"", "Tel: +974 4444 1234", "2026-08-15 10:31", // no Arabic: laid out left to right
		"شكرا لزيارتكم!", "قهوة عربية (كبيرة)", "باقی\u200cمانده", // Arabic only
		"قهوة عربية 2 x 12.50 QAR Latte", "قهوة 250 جم", "قهوة Extra-large (cold)", "الطلب 42",
		"ضريبة 5%", "الخصم (10%)", "ضريبة 20.00%: QAR 30.00 + QAR 6.00", "خصم ١٠٪",
		"هاتف: \u2066+974 4444 1234\u2069", "هاتف: \u200e+974", // the author's own marks
		"بطاقة **** 4242", "تاريخ التوريد: ٣٠/٠٩/٢٠٢٦",
	} {
		if got := keepNumberOrder(s); got != s {
			t.Errorf("%q changed to %q", s, got)
		}
	}
	// Marking twice changes nothing: a sale line's name is marked on its own and
	// again as part of the row.
	once := keepNumberOrder("هاتف: +974 4444 1234 @shopqa")
	if got := keepNumberOrder(once); got != once {
		t.Errorf("marked twice: %q, once: %q", got, once)
	}
	// A percentage and a bracketed one keep the order of the Unicode rules.
	if got := onPaper(t, keepNumberOrder("ab ضريبة 5%"), textraster.BaseRTL); !strings.HasPrefix(got, "%5 ") {
		t.Errorf("percentage prints %q", got)
	}
}

// In a left-to-right document a line's direction comes from its first letter:
// the marks do not change it.
func TestKeepNumberOrder_KeepsTheFirstLettersDirection(t *testing.T) {
	for _, s := range []string{"+974 4444 1234 هاتف", "#42 قهوة", "هاتف: +974 4444 1234"} {
		if got, want := onPaper(t, keepNumberOrder(s), textraster.BaseFirstStrong), onPaper(t, keepNumberOrder(s), textraster.BaseRTL); got != want {
			t.Errorf("%q prints %q, want %q", s, got, want)
		}
	}
	if got := onPaper(t, keepNumberOrder("Tel +974 4444 هاتف"), textraster.BaseFirstStrong); !strings.HasPrefix(got, "Tel +974 4444 ") {
		t.Errorf("an English line prints %q", got)
	}
}

// Every kind of row prints the phone number and the date like the same row
// with the value isolated by hand.
func TestDrawn_PhoneAndDateReadAsTyped(t *testing.T) {
	for _, value := range []string{"+974 4444 1234", "2026-08-15 10:31"} {
		for name, doc := range map[string]func(s string) Doc{
			"header":  func(s string) Doc { return Doc{Header: []string{s}} },
			"meta":    func(s string) Doc { return Doc{Meta: []string{s}} },
			"footer":  func(s string) Doc { return Doc{Footer: []string{s}} },
			"slip":    func(s string) Doc { return Doc{PaymentSlip: []string{s}} },
			"total":   func(s string) Doc { return Doc{Totals: []KV{{Label: s, Amount: "1.00"}}} },
			"payment": func(s string) Doc { return Doc{Payments: []KV{{Label: s, Amount: "1.00"}}} },
			"name":    func(s string) Doc { return Doc{Lines: []Line{{Name: s, Amount: "1.00"}}} },
			"sub":     func(s string) Doc { return Doc{Lines: []Line{{Name: "ق", Sub: s}}} },
			"qty": func(s string) Doc {
				return Doc{Lines: []Line{{Qty: "2", Name: s, Amount: "1.00"}}}
			},
		} {
			for _, rtl := range []bool{true, false} {
				plain, isolated := doc("هاتف: "+value), doc("هاتف: \u2066"+value+"\u2069")
				plain.RTL, isolated.RTL = rtl, rtl
				if !bytes.Equal(RenderJob(plain), RenderJob(isolated)) {
					t.Errorf("%s (rtl %v): %q is not printed as typed", name, rtl, value)
				}
			}
		}
	}
}
