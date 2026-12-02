//go:build tsecryptovision && windows

// Windows file I/O: FILE_FLAG_NO_BUFFERING|FILE_FLAG_WRITE_THROUGH.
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

const (
	flagNoBuffering  = 0x20000000
	flagWriteThrough = 0x80000000
)

type directFile struct {
	h    syscall.Handle
	wbuf []byte
	rbuf []byte
}

func openFile(path string, fc FileConfig) (BlockIO, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	disp := uint32(syscall.OPEN_EXISTING)
	if fc.Mode == IOCreate {
		_ = os.Remove(path)
		disp = syscall.CREATE_NEW
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, disp,
		syscall.FILE_ATTRIBUTE_NORMAL|flagNoBuffering|flagWriteThrough, 0)
	if err != nil {
		if winIsSharingViolation(err) {
			// share mode 0 is the exclusive lock: someone else (a second
			// till process, antivirus, indexer, backup) holds the file.
			return nil, &os.PathError{Op: "open", Path: path, Err: ErrCardInUse}
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &directFile{h: h, wbuf: alignedBuf(BlockSize, 4096), rbuf: alignedBuf(BlockSize, 4096)}, nil
}

func (f *directFile) WriteBlock(p []byte) error {
	if len(p) == 0 || len(p)%SectorSize != 0 || len(p) > BlockSize {
		return syscall.EINVAL
	}
	copy(f.wbuf, p)
	if _, err := syscall.Seek(f.h, 0, 0); err != nil {
		return err
	}
	var n uint32
	if err := syscall.WriteFile(f.h, f.wbuf[:len(p)], &n, nil); err != nil {
		return err
	}
	if int(n) != len(p) {
		return syscall.EIO
	}
	return nil
}

func (f *directFile) ReadBlock(p []byte) error {
	if len(p) != BlockSize {
		return syscall.EINVAL
	}
	if _, err := syscall.Seek(f.h, 0, 0); err != nil {
		return err
	}
	var n uint32
	if err := syscall.ReadFile(f.h, f.rbuf, &n, nil); err != nil {
		return err
	}
	if int(n) != BlockSize {
		return syscall.EIO
	}
	copy(p, f.rbuf)
	return nil
}

func (f *directFile) Close() error { return syscall.CloseHandle(f.h) }
