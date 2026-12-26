//go:build !unix

package db

import "os"

func sameOwner(_, _ os.FileInfo) bool { return true }
