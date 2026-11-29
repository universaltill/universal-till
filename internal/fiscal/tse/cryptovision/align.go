//go:build tsecryptovision

package cryptovision

import "unsafe"

// alignedBuf returns a zeroed n-byte slice whose first byte is aligned to
// align bytes (unbuffered I/O requires a sector-aligned buffer).
func alignedBuf(n, align int) []byte {
	raw := make([]byte, n+align)
	off := 0
	if rem := int(uintptr(unsafe.Pointer(&raw[0])) % uintptr(align)); rem != 0 {
		off = align - rem
	}
	return raw[off : off+n : off+n]
}
