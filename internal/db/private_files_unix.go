//go:build unix

package db

import (
	"os"
	"syscall"
)

// sameOwner reports whether a and b belong to one OS account; true when that
// is not known.
func sameOwner(a, b os.FileInfo) bool {
	x, ok := a.Sys().(*syscall.Stat_t)
	y, ok2 := b.Sys().(*syscall.Stat_t)
	return !ok || !ok2 || x.Uid == y.Uid
}
