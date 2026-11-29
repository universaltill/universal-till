//go:build tsecryptovision && darwin

// macOS file I/O: O_SYNC plus fcntl(F_NOCACHE), as the vendor library does
// (Go has no O_DIRECT on macOS).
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
	"os"
	"syscall"
)

const fNoCache = 48 // F_NOCACHE

type directFile struct {
	fd   int
	mode IOMode
	wbuf []byte
	rbuf []byte
}

func openFile(path string, fc FileConfig) (BlockIO, error) {
	flags := syscall.O_RDWR | syscall.O_SYNC
	if fc.Mode == IOCreate {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		flags |= syscall.O_CREAT | syscall.O_EXCL
	}
	fd, err := syscall.Open(path, flags|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if _, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), fNoCache, 1); e != 0 {
		_ = syscall.Close(fd)
		return nil, &os.PathError{Op: "fcntl F_NOCACHE", Path: path, Err: e}
	}
	return &directFile{fd: fd, mode: fc.Mode, wbuf: alignedBuf(BlockSize, 4096), rbuf: alignedBuf(BlockSize, 4096)}, nil
}

func (f *directFile) WriteBlock(p []byte) error {
	if len(p) == 0 || len(p)%SectorSize != 0 || len(p) > BlockSize {
		return syscall.EINVAL
	}
	n := len(p)
	copy(f.wbuf, p)
	if f.mode == IOCreate {
		// truncate to 0, then write the block zero-padded to 8 KiB.
		if err := syscall.Ftruncate(f.fd, 0); err != nil {
			return err
		}
		clear(f.wbuf[n:])
		n = BlockSize
	}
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
