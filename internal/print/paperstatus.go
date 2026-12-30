package print

import (
	"context"
	"io"
	"strings"
	"time"
)

// PaperState is what a receipt printer says about itself.
type PaperState int

const (
	// PaperUnknown: the printer cannot be asked (a system printer) or gave no
	// usable answer. Printing may well work.
	PaperUnknown PaperState = iota
	PaperOK
	PaperOut
	// PrinterUnreachable: no connection to the printer at all.
	PrinterUnreachable
)

// CannotPrint reports a state in which no receipt would come out.
func (s PaperState) CannotPrint() bool { return s == PaperOut || s == PrinterUnreachable }

const paperAskTimeout = 1500 * time.Millisecond

// paperStatusAsk is ESC/POS "DLE EOT 4": transmit the roll paper sensor status.
// Printers answer it at once, also when they are offline for lack of paper.
var paperStatusAsk = []byte{0x10, 0x04, 0x04}

// ReceiptPaper asks the receipt printer whether it has paper. It never prints
// and gives up after a moment.
func ReceiptPaper(ctx context.Context, cfg Config) PaperState {
	ctx, cancel := context.WithTimeout(ctx, paperAskTimeout)
	defer cancel()
	tr, err := NewTransport(cfg)
	if err != nil {
		return PaperUnknown
	}
	switch t := tr.(type) {
	case *networkTransport:
		return t.paper(ctx)
	case *deviceTransport:
		return devicePaper(strings.TrimSpace(t.path))
	}
	return PaperUnknown
}

func (t *networkTransport) paper(ctx context.Context) PaperState {
	release, err := acquireDest(ctx, "network:"+t.addr)
	if err != nil {
		return PaperUnknown // printing something else right now
	}
	defer release()
	conn, err := dialWithRetry(ctx, t.addr)
	if err != nil {
		return PrinterUnreachable
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(paperStatusAsk); err != nil {
		return PaperUnknown
	}
	var b [1]byte
	if _, err := io.ReadFull(conn, b[:]); err != nil {
		return PaperUnknown
	}
	return paperFromStatus(b[0])
}

// paperFromStatus reads the answer to DLE EOT 4: bits 1 and 4 are always set,
// 0 and 7 never; 5 and 6 say the roll has ended (2 and 3 only that it is low).
func paperFromStatus(b byte) PaperState {
	if b&0x93 != 0x12 {
		return PaperUnknown
	}
	if b&0x60 != 0 {
		return PaperOut
	}
	return PaperOK
}
