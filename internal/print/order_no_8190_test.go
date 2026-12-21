package print

import (
	"bytes"
	"strings"
	"testing"
)

// ut-docs#8190 (ADR-0259 d6): the order number is printed exactly as stored.
// Every assertion frames the whole number with its delimiters, so a surface
// that parses, pads, re-cases, strips a letter, clips or sorts fails.
var orderNo8190Cases = []string{"12", "B12", "AA99"}

func TestRender_OrderNoAsStored8190(t *testing.T) {
	for _, no := range orderNo8190Cases {
		d := sampleDoc()
		d.OrderNo, d.OrderLabel = no, "Order number"
		out := Render(d)
		framed := append(append(append([]byte{}, cmdBoldOn...), cmdDoubleOn...), []byte(no+"\n")...)
		framed = append(append(framed, cmdDoubleOff...), cmdBoldOff...)
		if !bytes.Contains(out, framed) {
			t.Fatalf("%q: not framed bold+double as stored: %q", no, out)
		}
	}
	// The letter form takes the same slot: swapping only the number text
	// reproduces the stream byte for byte.
	plain := sampleDoc()
	plain.OrderNo, plain.OrderLabel = "12", "Order number"
	for _, no := range []string{"B12", "AA99"} {
		letter := plain
		letter.OrderNo = no
		got := Render(letter)
		want := bytes.Replace(Render(plain), []byte("12\n"), []byte(no+"\n"), 1)
		if !bytes.Equal(got, want) {
			t.Fatalf("%q: stream differs beyond the number text:\n got %q\nwant %q", no, got, want)
		}
	}
}

func TestRenderText_OrderNoAsStored8190(t *testing.T) {
	for _, no := range orderNo8190Cases {
		d := sampleDoc()
		d.OrderNo, d.OrderLabel = no, "Order number"
		lines := strings.Split(RenderText(d), "\n")
		found := false
		for i, l := range lines {
			if strings.TrimSpace(l) == "Order number" {
				if i+1 >= len(lines) {
					t.Fatalf("%q: label is the last line", no)
				}
				if strings.TrimSpace(lines[i+1]) != no {
					t.Fatalf("%q: line after label = %q", no, lines[i+1])
				}
				found = true
			}
		}
		if !found {
			t.Fatalf("%q: label line missing in %q", no, lines)
		}
	}
}

func TestRenderKitchenTicket_OrderNoAsStored8190(t *testing.T) {
	for _, no := range orderNo8190Cases {
		tk := sampleTicket()
		tk.OrderNo = no
		out := RenderKitchenTicket(tk)
		framed := append(append(append([]byte{}, cmdDoubleOn...), []byte(no+"\n")...), cmdDoubleOff...)
		if !bytes.Contains(out, framed) {
			t.Fatalf("%q: not double-size as stored: %q", no, out)
		}
	}
}
