//go:build tsecryptovision && linux

// Create mode (the vendor's Android 11+ workaround), split out of
// fileio_linux.go so the Android work owns it. Behaviour follows the
// reference implementation se_msc_transport_ex.c of the cryptovision SE-API
// for C, V.3.1.3 (see the licence notice in fileio_linux.go; MIT, Copyright
// (c) 2019-2025 cv cryptovision GmbH, Munscheidstr. 14, 45886 Gelsenkirchen).
//
// ioSize (the vendor's mscSetIOSize, docs: 7680 on Android 11/12): in the
// reference the one value READ_SIZE is the length of every read, the length
// every create-mode write is zero-padded to, and the length of the clearing
// write. This file does the same: with IOSize n the file is n bytes, every
// read pulls n bytes (the rest of the 8 KiB buffer is zero) and every write is
// padded to n. Our encoder always builds a whole 8 KiB block, so a block whose
// bytes beyond n are all zero is accepted and trimmed to n; anything else is
// refused (the vendor returns ErrorBufferTooSmall).

package cryptovision

import (
	"os"
	"syscall"
)

// effectiveIOSize resolves Config IOSize: 0 means a whole block; otherwise a
// multiple of the 512-byte sector up to the 8 KiB block.
func effectiveIOSize(n int) (int, error) {
	if n == 0 {
		return BlockSize, nil
	}
	if n < SectorSize || n > BlockSize || n%SectorSize != 0 {
		return 0, syscall.EINVAL
	}
	return n, nil
}

// createWriteLen is the length a create-mode write of p goes out with: the
// ioSize. p must be a non-empty multiple of the sector size; any byte of p at
// or beyond ioSize must be zero (it is padding, not data).
func createWriteLen(p []byte, ioSize int) (int, error) {
	if len(p) == 0 || len(p)%SectorSize != 0 || len(p) > BlockSize {
		return 0, syscall.EINVAL
	}
	for _, b := range p[min(len(p), ioSize):] {
		if b != 0 {
			return 0, syscall.EINVAL
		}
	}
	return ioSize, nil
}

type createFile struct {
	*directFile
	ioSize int
}

// openCreate removes and re-creates the working file (O_CREAT|O_EXCL). A file
// another process holds is never removed from under it: the lock is probed
// first (ErrCardInUse), kept across the remove and the create, and the new
// file is locked before the probe lock is let go.
func openCreate(path string, fc FileConfig) (BlockIO, error) {
	size, err := effectiveIOSize(fc.IOSize)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	probe, err := probeHeld(path)
	if err != nil {
		return nil, err
	}
	if probe >= 0 {
		defer syscall.Close(probe)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	f, err := openDirect(path, syscall.O_RDWR|syscall.O_DIRECT|syscall.O_CREAT|syscall.O_EXCL)
	if err != nil {
		return nil, err
	}
	if err := lockHandle(f.fd, path); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &createFile{directFile: f, ioSize: size}, nil
}

// WriteBlock truncates to 0, seeks to 0 and writes the block zero-padded to
// the ioSize (the whole 8 KiB by default).
func (f *createFile) WriteBlock(p []byte) error {
	n, err := createWriteLen(p, f.ioSize)
	if err != nil {
		return err
	}
	if err := syscall.Ftruncate(f.fd, 0); err != nil {
		return err
	}
	k := copy(f.wbuf[:n], p)
	clear(f.wbuf[k:n])
	return f.pwrite(n)
}

// ReadBlock reads ioSize bytes from offset 0 into the front of p; the rest of
// the 8 KiB is zero.
func (f *createFile) ReadBlock(p []byte) error {
	if len(p) != BlockSize {
		return syscall.EINVAL
	}
	r, err := syscall.Pread(f.fd, f.rbuf[:f.ioSize], 0)
	if err != nil {
		return err
	}
	if r != f.ioSize {
		return syscall.EIO
	}
	copy(p, f.rbuf[:f.ioSize])
	clear(p[f.ioSize:])
	return nil
}
