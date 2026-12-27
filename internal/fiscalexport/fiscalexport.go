// Package fiscalexport checks and packs the two export files of the signing
// service for the shop's cloud archive (ADR-0296 decision 7, ut-docs#8977):
// the export of each day closing (a DSFinV-K ZIP in Germany) and the log of
// the signing device (a TAR).
package fiscalexport

import (
	"archive/tar"
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/universaltill/universal-till/internal/dayrecords"
)

// The archive kinds, and what a package says it holds.
const (
	KindClosing = "closing_export"
	KindDevice  = "device_export"

	ContentClosing = "closing"
	ContentWhole   = "whole_device_log"
	ContentNew     = "new_device_entries"
)

// partSize keeps every part under the archive's limit for one upload, also
// when it cannot be compressed.
const partSize = 5_000_000

// closingFile is in the folder of every closing of a DSFinV-K export.
const closingFile = "cashpointclosing.csv"

// entryTime reads the time from a log entry's name: Unixt_<seconds>_Sig-….log.
var entryTime = regexp.MustCompile(`^Unixt_(\d{1,12})_.*\.log$`)

// Log says what a device log holds. Times are Unix seconds from entry names.
type Log struct {
	Entries        int
	Oldest, Newest int64
}

// Info describes the file for the package's manifest.
type Info struct {
	StoreID, Day       string
	Kind, Content      string
	Name               string // the file's own name
	ClosingRef         string
	ClosingNo          string
	From, To           string
	LogOldest, LogLast int64
}

// Closings reads a closing export to its end and returns its closing folders.
// The service answers 200 with nothing when it has no file yet, so a file
// without a closing is an error.
func Closings(r io.ReaderAt, size int64) ([]string, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("closing export: %w", err)
	}
	var out []string
	for _, f := range zr.File {
		fr, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("closing export %s: %w", f.Name, err)
		}
		_, err = io.Copy(io.Discard, fr) // checks the checksum
		fr.Close()
		if err != nil {
			return nil, fmt.Errorf("closing export %s: %w", f.Name, err)
		}
		if path.Base(f.Name) == closingFile {
			out = append(out, path.Dir(f.Name))
		}
	}
	if len(out) == 0 {
		return nil, errors.New("closing export: no closing in it")
	}
	slices.Sort(out)
	return out, nil
}

// ScanLog reads a device log to its end.
func ScanLog(r io.Reader) (Log, error) {
	var l Log
	tail := &tailReader{r: r}
	err := eachEntry(tail, func(h *tar.Header, _ io.Reader) error {
		if at, ok := timeOf(h.Name); ok {
			if l.Entries == 0 || at < l.Oldest {
				l.Oldest = at
			}
			l.Newest = max(l.Newest, at)
			l.Entries++
		}
		return nil
	})
	if err != nil {
		return Log{}, err
	}
	if l.Entries == 0 {
		return Log{}, errors.New("device log: no log entry in it")
	}
	// A TAR ends with two empty blocks. Go accepts a file without them, but
	// here it would be a download that was cut between two entries.
	if tail.zeros < 1024 {
		return Log{}, errors.New("device log: the end is missing")
	}
	return l, nil
}

// NewEntries writes a device log of the entries at or after since. Whatever
// has no time in its name (certificates, the device's data) always goes along.
func NewEntries(w io.Writer, r io.Reader, since int64) (int, error) {
	tw := tar.NewWriter(w)
	n := 0
	err := eachEntry(r, func(h *tar.Header, body io.Reader) error {
		if at, ok := timeOf(h.Name); ok {
			if at < since {
				return nil
			}
			n++
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err := io.Copy(tw, body)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, tw.Close()
}

func eachEntry(r io.Reader, do func(*tar.Header, io.Reader) error) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, r)
			return err
		}
		if err == nil {
			err = do(h, tr)
		}
		if err != nil {
			return fmt.Errorf("device log: %w", err)
		}
	}
}

func timeOf(name string) (int64, bool) {
	m := entryTime.FindStringSubmatch(path.Base(name))
	if m == nil {
		return 0, false
	}
	at, err := strconv.ParseInt(m[1], 10, 64)
	return at, err == nil && at > 0
}

// tailReader counts the zero bytes at the end of what was read.
type tailReader struct {
	r     io.Reader
	zeros int64
}

func (t *tailReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	i := n
	for i > 0 && p[i-1] == 0 {
		i--
	}
	if i > 0 {
		t.zeros = 0
	}
	t.zeros += int64(n - i)
	return n, err
}

const readme = `One export file of the signing service, as it was received.

closing-export.zip  the export of a day closing (DSFinV-K in Germany)
device-log.tar      the log of the signing device (TSE export, TAR)

manifest.json says which file this is, for which closing, and its SHA-256
checksum. "content": "whole_device_log" is the complete log since the device
started. "new_device_entries" holds only the entries since shortly before the
last stored log; every entry is unchanged. All of them together give the whole
log.
A large file is stored in several packages of the same day. To get it back,
put the files that end in ".part-001-of-..." together in the order of their
numbers. The checksum in the manifest is that of the whole file.
`

type manifest struct {
	FormatVersion int    `json:"format_version"`
	Kind          string `json:"kind"`
	Content       string `json:"content"`
	StoreID       string `json:"store_id"`
	Day           string `json:"day"`
	ClosingRef    string `json:"closing_ref"`
	ClosingNo     string `json:"closing_no"`
	From          string `json:"asked_from,omitempty"`
	To            string `json:"asked_to,omitempty"`
	Oldest        string `json:"oldest_entry,omitempty"`
	Newest        string `json:"newest_entry,omitempty"`
	File          string `json:"file"`
	Size          int64  `json:"file_size"`
	SHA256        string `json:"file_sha256"`
	Part          int    `json:"part"`
	Parts         int    `json:"parts"`
}

// Pack hands the file to send as one package, or as several parts when it is
// too large for one upload. The first error of send ends it.
func Pack(i Info, r io.ReaderAt, size int64, send func(dayrecords.Package) error) error {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(r, 0, size)); err != nil {
		return fmt.Errorf("%s: %w", i.Name, err)
	}
	m := manifest{FormatVersion: 1, Kind: i.Kind, Content: i.Content, StoreID: i.StoreID, Day: i.Day, ClosingRef: i.ClosingRef, ClosingNo: i.ClosingNo,
		From: i.From, To: i.To, Oldest: stamp(i.LogOldest), Newest: stamp(i.LogLast), File: i.Name, Size: size, SHA256: hex.EncodeToString(h.Sum(nil)),
		Parts: int((size + partSize - 1) / partSize)}
	for m.Part = 1; m.Part <= m.Parts; m.Part++ {
		at := int64(m.Part-1) * partSize
		body := make([]byte, min(partSize, size-at))
		if _, err := io.ReadFull(io.NewSectionReader(r, at, int64(len(body))), body); err != nil {
			return fmt.Errorf("%s: %w", i.Name, err)
		}
		name := i.Name
		if m.Parts > 1 {
			name = fmt.Sprintf("%s.part-%03d-of-%03d", i.Name, m.Part, m.Parts)
		}
		mb, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return fmt.Errorf("%s: %w", i.Name, err)
		}
		p, err := dayrecords.Pack(i.Day, []dayrecords.File{{Name: name, Body: body}, {Name: "manifest.json", Body: mb}, {Name: "README.txt", Body: []byte(readme)}})
		if err != nil {
			return fmt.Errorf("%s: %w", i.Name, err)
		}
		if err := send(p); err != nil {
			return err
		}
	}
	return nil
}

func stamp(unix int64) string {
	if unix == 0 {
		return ""
	}
	return time.Unix(unix, 0).UTC().Format(time.RFC3339)
}
