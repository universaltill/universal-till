//go:build tsecryptovision && !linux && !darwin && !windows

package cryptovision

import (
	"errors"
	"runtime"
)

func openFile(string, FileConfig) (BlockIO, error) {
	return nil, errors.New("cryptovision TSE: unbuffered file I/O is not implemented on " + runtime.GOOS) // core-neutral:allow driver moves to the fiscal module repo with #7471
}
