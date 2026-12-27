// Package dayrecords builds the package of till and signature records of one
// sales day for the shop's cloud archive (ADR-0296, ut-docs#8977): a ZIP of
// CSV tables with a list of checksums. The same records always give the same
// bytes, so an unchanged day has the same checksum. The till's part only: the
// cloud decides whether it takes packages and how long it keeps them.
package dayrecords

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Kind is the archive kind in the cloud.
const Kind = "day_records"

// formatVersion changes when the layout of the ZIP changes.
const formatVersion = 1

// readme explains the file to whoever opens it in ten years.
const readme = `Till records of one sales day.

Each .csv file is one table: UTF-8, comma separated, first line = column names.
Money is in the smallest unit of the currency (1234 = 12.34 EUR).
Times are as the till stored them; "Z" at the end means UTC.
sale_id in the other tables is id in sales.csv.
unsigned_sales.csv lists the sales made while the signing device could not be
reached. settled_at is empty when no signature was found or added later.
manifest.json lists every table with its number of rows and its SHA-256 checksum.
fiscal_sign_journal.csv lists signatures whose sale was never saved.
cash_movements.csv lists cash put into (+) or taken out of (-) the drawer.
Not included: names of customers and staff, and text typed by staff (notes,
reasons, payment references).
This is not the export of the signing device (TAR) and not a DSFinV-K file.
`

// Package is one built day.
type Package struct {
	Day    string
	Period string // the archive key: the day, then the start of the checksum
	SHA256 string
	Sales  int
	ZIP    []byte
}

type manifestFile struct {
	Name   string `json:"name"`
	Rows   int    `json:"rows"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	FormatVersion int            `json:"format_version"`
	Day           string         `json:"day"`
	StoreID       string         `json:"store_id"`
	Sales         int            `json:"sales"`
	Files         []manifestFile `json:"files"`
}

// Build makes the package of one day from its tables.
func Build(storeID string, d data.DayRecords) (Package, error) {
	var files []File
	m := manifest{FormatVersion: formatVersion, Day: d.Day, StoreID: storeID, Sales: d.Sales}
	for _, t := range d.Tables {
		var b bytes.Buffer
		cw := csv.NewWriter(&b)
		_ = cw.Write(t.Columns)
		_ = cw.WriteAll(t.Rows) // flushes; Error below reports both
		if err := cw.Error(); err != nil {
			return Package{}, fmt.Errorf("day records %s: %w", t.Name, err)
		}
		name := t.Name + ".csv"
		files = append(files, File{name, b.Bytes()})
		m.Files = append(m.Files, manifestFile{Name: name, Rows: len(t.Rows), SHA256: sum(b.Bytes())})
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Package{}, fmt.Errorf("day records manifest: %w", err)
	}
	p, err := Pack(d.Day, append(files, File{"manifest.json", mb}, File{"README.txt", []byte(readme)}))
	p.Sales = d.Sales
	return p, err
}

// File is one file of a package.
type File struct {
	Name string
	Body []byte
}

// Pack makes the package of day from files. The same files give the same bytes.
func Pack(day string, files []File) (Package, error) {
	// A fixed file time: the build time would make every build different.
	at, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return Package{}, fmt.Errorf("day records: %w", err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate, Modified: at})
		if err == nil {
			_, err = w.Write(f.Body)
		}
		if err != nil {
			return Package{}, fmt.Errorf("day records %s: %w", f.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return Package{}, fmt.Errorf("day records: %w", err)
	}
	h := sum(buf.Bytes())
	return Package{Day: day, Period: day + "T-" + h[:16], SHA256: h, ZIP: buf.Bytes()}, nil
}

// Content is the JSON the archive stores for p.
func (p Package) Content() ([]byte, error) {
	return json.Marshal(struct {
		Format string `json:"format"`
		SHA256 string `json:"sha256"`
		ZIP    string `json:"zip_base64"`
	}{"zip", p.SHA256, base64.StdEncoding.EncodeToString(p.ZIP)})
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
