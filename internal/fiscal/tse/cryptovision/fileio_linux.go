//go:build tsecryptovision && linux

// Package cryptovision file I/O for Linux and Android (GOOS=android also
// satisfies the linux build tag): open with O_DIRECT, always at offset 0.
//
// The unbuffered-open behaviour in this file (flags, whole-block write, exact
// 8 KiB read, the create-mode re-create and truncate-and-pad) follows the
// reference implementation se_msc_transport_ex.c of the cryptovision SE-API
// for C, V.3.1.3, which is licensed as follows:
//
//   Copyright (c) 2019-2025 cv cryptovision GmbH, Munscheidstr. 14, 45886
//   Gelsenkirchen, Germany
//
//   Permission is hereby granted, free of charge, to any person obtaining a
//   copy of this software and associated documentation files (the
//   "Software"), to deal in the Software without restriction, including
//   without limitation the rights to use, copy, modify, merge, publish,
//   distribute, sublicense, and/or sell copies of the Software, and to
//   permit persons to whom the Software is furnished to do so, subject to
//   the following conditions:
//
//   The above copyright notice and this permission notice shall be included
//   in all copies or substantial portions of the Software.
//
//   THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS
//   OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
//   MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
//   IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY
//   CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
//   TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
//   SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

package cryptovision

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

type directFile struct {
	fd   int
	wbuf []byte // 4 KiB aligned, BlockSize
	rbuf []byte
}

func openFile(path string, fc FileConfig) (BlockIO, error) {
	if fc.Mode == IOCreate {
		return openCreate(path, fc)
	}
	f, err := openDirect(path, syscall.O_RDWR|syscall.O_DIRECT)
	if err != nil {
		return nil, err
	}
	// One process at a time (design 2.5): an advisory exclusive lock, taken
	// without blocking. The lock goes with the descriptor on Close or exit.
	// UNVERIFIED on vfat/exFAT with a real reader (gate H9).
	if err := lockHandle(f.fd, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// lockHandle takes the exclusive lock on an open working file. Held by
// someone else = ErrCardInUse. A storage layer that has no flock at all
// (ENOLCK, ENOTSUP, ENOSYS: possible behind Android's storage layer,
// UNVERIFIED) is not an error: the data-dir lock (layer 1) still holds.
func lockHandle(fd int, path string) error {
	err := flockExclusive(fd)
	switch {
	case err == nil, errors.Is(err, syscall.ENOLCK), errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.ENOSYS):
		return nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return fmt.Errorf("%w: %s", ErrCardInUse, path)
	}
	return &os.PathError{Op: "flock", Path: path, Err: err}
}

// probeHeld opens the existing working file read-only and takes its lock. It
// returns ErrCardInUse when another process holds it. The returned descriptor
// (-1 when there is no file, or no lock support) keeps the lock until the
// caller closes it, so a second create-mode opener cannot pass the same probe
// while the first is re-creating the file.
func probeHeld(path string) (int, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil // no file yet (or unreadable): the create decides
	}
	if err := lockHandle(fd, path); err != nil {
		_ = syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

func flockExclusive(fd int) error {
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err != syscall.EINTR {
			return err
		}
	}
}

// openDirect opens path with the given flags (O_CLOEXEC is added).
func openDirect(path string, flags int) (*directFile, error) {
	fd, err := syscall.Open(path, flags|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &directFile{fd: fd, wbuf: alignedBuf(BlockSize, 4096), rbuf: alignedBuf(BlockSize, 4096)}, nil
}

func (f *directFile) WriteBlock(p []byte) error {
	if len(p) == 0 || len(p)%SectorSize != 0 || len(p) > BlockSize {
		return syscall.EINVAL
	}
	n := len(p)
	copy(f.wbuf, p)
	return f.pwrite(n)
}

func (f *directFile) pwrite(n int) error {
	w, err := syscall.Pwrite(f.fd, f.wbuf[:n], 0)
	if err != nil {
		return err
	}
	if w != n {
		return syscall.EIO
	}
	return nil
}

func (f *directFile) ReadBlock(p []byte) error {
	if len(p) != BlockSize {
		return syscall.EINVAL
	}
	r, err := syscall.Pread(f.fd, f.rbuf, 0)
	if err != nil {
		return err
	}
	if r != BlockSize {
		return syscall.EIO
	}
	copy(p, f.rbuf)
	return nil
}

func (f *directFile) Close() error { return syscall.Close(f.fd) }
