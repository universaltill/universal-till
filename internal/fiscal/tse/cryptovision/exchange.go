//go:build tsecryptovision

package cryptovision

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"syscall"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// IOMode selects how the working file is used.
type IOMode int

const (
	// IODirect opens the existing TSE-IO.bin unbuffered (O_DIRECT or the
	// platform equivalent).
	IODirect IOMode = iota
	// IOCreate is the vendor's Android 11+ workaround: on open the file is
	// removed and re-created O_CREAT|O_EXCL, and every write truncates the
	// file, seeks to 0 and writes the block zero-padded to the full 8 KiB.
	// Which mode a given tablet needs is hardware gate H3/H4.
	IOCreate
)

// FileConfig is what the file layer needs.
type FileConfig struct {
	Mode IOMode
	// IOSize is the chunk size of the Android 11+ workaround (0 = whole
	// block). Unused until the Android work implements it.
	IOSize int
}

// BlockIO is the raw TSE-IO.bin: whole-block write, whole 8 KiB read, always
// at offset 0. Implementations: the platform file (fileio_*.go) and the
// simulator.
type BlockIO interface {
	WriteBlock(p []byte) error
	ReadBlock(p []byte) error
	Close() error
}

// BlockOpener opens the working file at path.
type BlockOpener func(path string, fc FileConfig) (BlockIO, error)

// classifyIO turns a file-layer error into a fail-closed Kind. A removed card
// (ENODEV, EIO, ENXIO, ESTALE, ENOENT) is `disconnected`; EBUSY, which is
// what a clogged Android storage layer is expected to look like, is
// `io_blocked` (UNVERIFIED: hardware gate H3/H5). Everything else is
// `transport_failure`.
func classifyIO(op string, err error) *tse.Error {
	if k, ok := osClassify(err); ok {
		return &tse.Error{Kind: k, Op: op, RemainingTries: -1, Err: err}
	}
	k := tse.KindTransportFailure
	switch {
	case errors.Is(err, io.ErrClosedPipe), errors.Is(err, fs.ErrClosed), errors.Is(err, fs.ErrNotExist),
		errors.Is(err, syscall.EIO), errors.Is(err, syscall.ENODEV), errors.Is(err, syscall.ENXIO),
		errors.Is(err, syscall.ESTALE):
		k = tse.KindDisconnected
	case errors.Is(err, ErrCardInUse):
		k = tse.KindBusy
	case errors.Is(err, syscall.EBUSY):
		k = tse.KindIOBlocked
	}
	return &tse.Error{Kind: k, Op: op, RemainingTries: -1, Err: err}
}

func randomToken() [4]byte {
	var t [4]byte
	_, _ = rand.Read(t[:])
	return t
}

// exchange performs one write + poll-read cycle and returns the response
// fragment. It enforces the programmatic timeout the vendor requires on top of
// the card's own, and honours ctx. d.mu must be held.
func (d *Driver) exchange(ctx context.Context, op string, mode uint16, data []byte, first bool) ([]byte, error) {
	token := d.cfg.Token()
	blk, err := EncodeBlock(token, mode, data)
	if err != nil {
		return nil, err
	}
	if err := d.io.WriteBlock(blk); err != nil {
		return nil, d.fail(classifyIO(op, err))
	}
	deadline := d.cfg.Now().Add(d.cfg.Timeout)
	buf := d.readBuf
	for {
		if err := ctx.Err(); err != nil {
			return nil, &tse.Error{Kind: tse.KindTimeout, Op: op, RemainingTries: -1, Err: err}
		}
		if err := d.io.ReadBlock(buf); err != nil {
			return nil, d.fail(classifyIO(op, err))
		}
		st, frag, x := decodeBlock(buf, token)
		switch st {
		case respValid:
			return append([]byte(nil), frag...), nil
		case respBusy:
			if !d.cfg.Now().Before(deadline) {
				return nil, &tse.Error{Kind: tse.KindTimeout, Op: op, Retryable: true, RemainingTries: -1, Detail: "card stayed busy past our deadline"}
			}
			if err := d.cfg.Sleep(ctx, d.cfg.PollInterval); err != nil {
				return nil, &tse.Error{Kind: tse.KindTimeout, Op: op, RemainingTries: -1, Err: err}
			}
		case respTimeout:
			return nil, &tse.Error{Kind: tse.KindTimeout, Op: op, Code: lfTimeout, Retryable: true, RemainingTries: -1, Detail: "card reported its own timeout"}
		case respInternal:
			return nil, &tse.Error{Kind: tse.KindTransportFailure, Op: op, Code: 0xFF00 | x, RemainingTries: -1, Detail: "card internal error"}
		case respNotTSE, respEchoToken:
			k := tse.KindTransportFailure
			detail := "response is not from the TSE"
			if first {
				k, detail = tse.KindDeviceNotFound, "no TSE answered on this volume"
			}
			return nil, d.fail(&tse.Error{Kind: k, Op: op, RemainingTries: -1, Detail: detail})
		}
	}
}
