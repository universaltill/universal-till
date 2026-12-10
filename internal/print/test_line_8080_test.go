package print

import (
	"bytes"
	"strings"
	"testing"
)

const testLine8080 = "TEST - not a real sale"

func TestRenderText_TestLine_TopAndBottom(t *testing.T) {
	for _, withFooter := range []bool{true, false} {
		d := sampleDoc()
		d.Header = []string{"1 High St"}
		d.TestLine = testLine8080
		if !withFooter {
			d.Footer = nil
		}
		out := RenderText(d)
		if n := strings.Count(out, testLine8080); n != 2 {
			t.Fatalf("footer=%v: line count = %d, want 2\n%s", withFooter, n, out)
		}
		first := strings.Index(out, testLine8080)
		last := strings.LastIndex(out, testLine8080)
		if !(strings.Index(out, "1 High St") < first && first < strings.Index(out, strings.Repeat("-", Width))) {
			t.Errorf("footer=%v: top line not between Header and first rule\n%s", withFooter, out)
		}
		if d.Footer != nil && last < strings.LastIndex(out, d.Footer[len(d.Footer)-1]) {
			t.Errorf("bottom line must follow the last Footer row\n%s", out)
		}
		if !strings.HasSuffix(strings.TrimRight(out, "\n"), testLine8080) {
			t.Errorf("bottom line must be the last row\n%s", out)
		}
	}
}

func TestRenderText_TestLine_BeforeOrderNo(t *testing.T) {
	d := sampleDoc()
	d.OrderNo, d.OrderLabel = "A17", "Order no."
	d.TestLine = testLine8080
	out := RenderText(d)
	if strings.Index(out, testLine8080) > strings.Index(out, "Order no.") {
		t.Errorf("top line must precede the order number\n%s", out)
	}
}

func TestRender_TestLine_TopAndBottomBold(t *testing.T) {
	for _, cs := range []string{"ascii", "cp858"} {
		for _, withFooter := range []bool{true, false} {
			d := sampleDoc()
			d.Charset = cs
			d.TestLine = testLine8080
			if !withFooter {
				d.Footer = nil
			}
			out := Render(d)
			if n := bytes.Count(out, []byte(testLine8080)); n != 2 {
				t.Fatalf("%s footer=%v: count = %d, want 2", cs, withFooter, n)
			}
			bold := append(append(append([]byte{}, cmdBoldOn...), []byte(testLine8080+"\n")...), cmdBoldOff...)
			if n := bytes.Count(out, bold); n != 2 {
				t.Errorf("%s footer=%v: bold-wrapped rows = %d, want 2", cs, withFooter, n)
			}
			i := bytes.LastIndex(out, []byte(testLine8080))
			if !bytes.HasSuffix(out, append(append(append([]byte{}, []byte(testLine8080+"\n")...), cmdBoldOff...), append(cmdAlignLeft, cmdFeedCut...)...)) {
				t.Errorf("%s footer=%v: bottom line must end the doc before cut (at %d)", cs, withFooter, i)
			}
			if withFooter {
				if bytes.LastIndex(out, []byte(sampleDoc().Footer[len(sampleDoc().Footer)-1])) > i {
					t.Errorf("bottom line must follow the last Footer row")
				}
			}
		}
	}
}

func TestRender_TestLine_TopBeforeOrderNoAfterHeader(t *testing.T) {
	d := sampleDoc()
	d.Header = []string{"1 High St"}
	d.OrderNo, d.OrderLabel = "A17", "Order no."
	d.TestLine = testLine8080
	out := Render(d)
	h := bytes.Index(out, []byte("1 High St"))
	tl := bytes.Index(out, []byte(testLine8080))
	ol := bytes.Index(out, []byte("Order no."))
	if !(h < tl && tl < ol) {
		t.Errorf("order wrong: header %d test %d order %d", h, tl, ol)
	}
}

func TestTestLine_LongTranslationWrapsNeverClips(t *testing.T) {
	long := "TEST - das ist ausdruecklich kein echter Verkauf und keine gueltige Quittung"
	d := sampleDoc()
	d.TestLine = long
	for _, out := range []string{RenderText(d), string(Render(d))} {
		for _, w := range strings.Fields(long) {
			if strings.Count(out, w) < 2 {
				t.Errorf("word %q lost (count %d)", w, strings.Count(out, w))
			}
		}
	}
	for _, r := range testLineRows(long) {
		if displayWidth(r) > Width {
			t.Errorf("row %q wider than %d", r, Width)
		}
	}
}

func TestTestLine_WhitespaceOnlyIsNothing(t *testing.T) {
	d := sampleDoc()
	base, baseText := Render(d), RenderText(d)
	d.TestLine = "  \t "
	if !bytes.Equal(Render(d), base) || RenderText(d) != baseText {
		t.Error("whitespace-only TestLine must print nothing")
	}
}

func TestTestLine_EmptyIsByteIdentical(t *testing.T) {
	a, b := sampleDoc(), sampleDoc()
	b.TestLine = ""
	if !bytes.Equal(Render(a), Render(b)) || RenderText(a) != RenderText(b) {
		t.Error("empty TestLine changed output")
	}
	if strings.Contains(RenderText(a), "TEST") {
		t.Error("sampleDoc unexpectedly contains TEST")
	}
}

func TestPaperDoc_SanitisesTestLine(t *testing.T) {
	d := sampleDoc()
	d.TestLine = "TEST\x07 - not a real sale"
	out := RenderText(d)
	if strings.ContainsRune(out, 0x07) {
		t.Error("control char leaked into RenderText")
	}
	if !strings.Contains(out, "TEST") {
		t.Error("line missing")
	}
}
