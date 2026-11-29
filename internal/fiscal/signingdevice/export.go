package signingdevice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Export failure reasons; each maps to a "fiscal.device.export.error.<reason>"
// key.
const (
	ExportReasonChecksum    = "checksum"
	ExportReasonTooLarge    = "too_large_unverified"
	ExportReasonCardRemoved = "card_removed"
	ExportReasonGeneric     = "generic"
)

// ErrNeedAdminPIN: the unauthenticated and TimeAdmin attempts were refused;
// ask the owner for the Admin PIN (role per command is UNVERIFIED on a real
// card; the simulator assumes Admin).
var ErrNeedAdminPIN = errors.New("signingdevice: the export needs the Admin PIN")

// ExportError carries a UI reason and never a path or vendor detail.
type ExportError struct {
	Reason string
	Err    error
}

func (e *ExportError) Error() string { return "signingdevice: export failed: " + e.Reason }
func (e *ExportError) Unwrap() error { return e.Err }

// ExportOptions configures one export.
type ExportOptions struct {
	// Dir is the output directory (paths.Data("fiscal","exports",<serial>)),
	// created 0700 first.
	Dir string
	// AdminPIN is used only when the unauthenticated and the stored TimeAdmin
	// attempts were refused. Optional.
	AdminPIN tse.Secret
	// Sure acknowledges the wrong-PIN guard (design 2.2 rule 5).
	Sure bool
	// AfterWrite is a test seam called with the final file path before the
	// read-back (tests corrupt the file here).
	AfterWrite func(path string)
}

// ExportResult describes a verified export. SHA256 is hex.
type ExportResult struct {
	File        string // base name of the TAR
	SHA256      string
	Size        int64
	FromCounter uint64
	ToCounter   uint64
	At          time.Time
}

// ExportIndexEntry is one line of index.json.
type ExportIndexEntry struct {
	File        string    `json:"file"`
	SHA256      string    `json:"sha256"`
	Size        int64     `json:"size"`
	FromCounter uint64    `json:"from_counter"`
	ToCounter   uint64    `json:"to_counter"`
	At          time.Time `json:"at"`
}

type exportIndex struct {
	Serial  string             `json:"serial"`
	Exports []ExportIndexEntry `json:"exports"`
}

// ListExports reads index.json of dir (newest last); a missing index is empty.
func ListExports(dir string) ([]ExportIndexEntry, error) {
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ix exportIndex
	if err := json.Unmarshal(b, &ix); err != nil {
		return nil, err
	}
	return ix.Exports, nil
}

func isAuthRefusal(err error) bool {
	k := tse.KindOf(err)
	return k == tse.KindNotAuthenticated || k == tse.KindNotAuthorized
}

// Export writes the card's log to disk inside Maintenance: TAR, its sha256,
// the logging certificates and serial numbers, and index.json. Order of
// authentication: none, the stored TimeAdmin PIN, then the Admin PIN. The
// TAR goes to a temp file, is fsynced, renamed, read back and compared; only
// then is it indexed. A failed or fragmented (C5, UNVERIFIED) export leaves
// no TAR behind.
func (s *Service) Export(ctx context.Context, opt ExportOptions, guard *PinGuard) (ExportResult, error) {
	if opt.Dir == "" {
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: errors.New("no export directory")}
	}
	if err := os.MkdirAll(opt.Dir, 0o700); err != nil {
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
	}
	var res ExportResult
	// Never the stored PIN for another card, nor one the card already refused.
	timePIN, _ := s.storedTimeAdminPIN()
	merr := s.Maintenance(ctx, "export", func(ctx context.Context, dev tse.Device) error {
		attempt := func() error {
			r, err := exportOnce(ctx, dev, s.Status().Serial, opt, s.now())
			res = r
			return err
		}
		err := attempt()
		if isAuthRefusal(err) && !timePIN.IsZero() {
			err = tse.WithAuth(ctx, dev, tse.UserTimeAdmin, timePIN, attempt)
			if wrongPIN(err) {
				s.noteTimeAdminAuth(err)
			}
		}
		if isAuthRefusal(err) {
			if opt.AdminPIN.IsZero() {
				return ErrNeedAdminPIN
			}
			if guard != nil {
				if gerr := guard.Check(tse.UserAdmin, opt.Sure); gerr != nil {
					return gerr
				}
			}
			err = tse.WithAuth(ctx, dev, tse.UserAdmin, opt.AdminPIN, attempt)
			if guard != nil {
				guard.Note(tse.UserAdmin, err)
			}
		}
		return err
	})
	if merr != nil {
		var ee *ExportError
		switch {
		case errors.Is(merr, ErrNeedAdminPIN), errors.Is(merr, ErrNeedsSure), errors.As(merr, &ee):
			return ExportResult{}, merr
		}
		return ExportResult{}, &ExportError{Reason: exportReason(merr), Err: merr}
	}
	return res, nil
}

func exportReason(err error) string {
	switch k := tse.KindOf(err); k {
	case tse.KindNotImplemented:
		return ExportReasonTooLarge
	case tse.KindDeviceNotFound, tse.KindDisconnected, tse.KindTransportFailure, tse.KindIOBlocked:
		return ExportReasonCardRemoved
	}
	return ExportReasonGeneric
}

func exportOnce(ctx context.Context, dev tse.Device, serial string, opt ExportOptions, now time.Time) (ExportResult, error) {
	ctrs, err := dev.GetCurrentLoggingSignatureCounters(ctx)
	if err != nil {
		return ExportResult{}, err
	}
	tmp, err := os.CreateTemp(opt.Dir, ".export-*.tmp")
	if err != nil {
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // a no-op after the rename
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(tmp, h)}
	if err := dev.ExportLogMessages(ctx, cw); err != nil {
		_ = tmp.Close()
		return ExportResult{}, err
	}
	certs, err := dev.ExportLoggingCertificates(ctx)
	if err != nil {
		_ = tmp.Close()
		return ExportResult{}, err
	}
	serials, err := dev.ExportSerialNumbers(ctx)
	if err != nil {
		_ = tmp.Close()
		return ExportResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
	}
	if err := tmp.Close(); err != nil {
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
	}
	at := now.UTC()
	name := fmt.Sprintf("%s_%d-%d.tar", at.Format("20060102T150405Z"), ctrs.Min, ctrs.Max)
	final := filepath.Join(opt.Dir, name)
	if err := os.Rename(tmpName, final); err != nil {
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
	}
	syncDir(opt.Dir)
	if opt.AfterWrite != nil {
		opt.AfterWrite(final)
	}
	want := hex.EncodeToString(h.Sum(nil))
	got, size, err := fileSHA256(final)
	if err != nil || got != want || size != cw.n {
		_ = os.Remove(final)
		return ExportResult{}, &ExportError{Reason: ExportReasonChecksum, Err: err}
	}
	for n, b := range map[string][]byte{name + ".sha256": []byte(want + "  " + name + "\n"), "certificates.bin": certs, "serials.bin": serials} {
		if err := writeFileAtomic(filepath.Join(opt.Dir, n), b); err != nil {
			_ = os.Remove(final)
			return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
		}
	}
	entry := ExportIndexEntry{File: name, SHA256: want, Size: size, FromCounter: ctrs.Min, ToCounter: ctrs.Max, At: at}
	ix := exportIndex{Serial: serial}
	if old, err := ListExports(opt.Dir); err == nil {
		ix.Exports = old
	}
	ix.Exports = append(ix.Exports, entry)
	b, _ := json.MarshalIndent(ix, "", "  ")
	if err := writeFileAtomic(filepath.Join(opt.Dir, "index.json"), b); err != nil {
		return ExportResult{}, &ExportError{Reason: ExportReasonGeneric, Err: err}
	}
	return ExportResult{File: name, SHA256: want, Size: size, FromCounter: ctrs.Min, ToCounter: ctrs.Max, At: at}, nil
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// syncDir makes the rename durable where the OS lets a directory be synced.
func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
