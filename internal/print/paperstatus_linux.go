//go:build linux

package print

import (
	"os"

	"golang.org/x/sys/unix"
)

// lpGetStatus is LPGETSTATUS of linux/lp.h, which usblp answers with the USB
// printer class port status; bit 5 is "paper empty".
const (
	lpGetStatus  = 0x060b
	lpPaperEmpty = 0x20
)

func devicePaper(path string) PaperState {
	f, err := os.OpenFile(path, os.O_WRONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return PrinterUnreachable
		}
		return PaperUnknown // busy or not ours to open
	}
	defer f.Close()
	st, err := unix.IoctlGetInt(int(f.Fd()), lpGetStatus)
	if err != nil {
		return PaperUnknown
	}
	if st&lpPaperEmpty != 0 {
		return PaperOut
	}
	return PaperOK
}
