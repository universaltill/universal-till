package print

import (
	"context"
	"io"
	"net"
	"testing"
)

func askFake(t *testing.T, answer []byte) PaperState {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		var ask [3]byte
		if _, err := io.ReadFull(c, ask[:]); err != nil || string(ask[:]) != string(paperStatusAsk) {
			return
		}
		_, _ = c.Write(answer)
	}()
	return ReceiptPaper(context.Background(), Config{Mode: "network", Address: ln.Addr().String()})
}

func TestReceiptPaper(t *testing.T) {
	for name, tc := range map[string]struct {
		answer []byte
		want   PaperState
	}{
		"paper":      {[]byte{0x12}, PaperOK},
		"low":        {[]byte{0x1e}, PaperOK},
		"no paper":   {[]byte{0x72}, PaperOut},
		"not status": {[]byte{0xff}, PaperUnknown},
		"silent":     {nil, PaperUnknown},
	} {
		if got := askFake(t, tc.answer); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	if got := ReceiptPaper(context.Background(), Config{Mode: "network", Address: addr}); got != PrinterUnreachable {
		t.Errorf("switched off: %v", got)
	}
	if got := ReceiptPaper(context.Background(), Config{Mode: "off"}); got != PaperUnknown {
		t.Errorf("no printer: %v", got)
	}
}
