// Package unsignedsales builds the export of sales that completed unsigned
// (the signer was unreachable or switched off) and sends that same list to a
// destination the shop sets. It never signs a sale and never changes a stored
// sale (ADR-0056). It makes no claim about who may receive the list or in what
// format: the recipient is the owner's to confirm in writing.
package unsignedsales

import (
	"encoding/csv"
	"encoding/json"
	"io"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Version is the version field of a sent batch. ExportVersion is the one of the
// JSON download, which also lists the outages (ut-docs#8218); a batch does not.
const (
	Version       = "unsigned_sales.v1"
	ExportVersion = "unsigned_sales.v2"
)

// WriteOutagesCSV writes the outages as a file of their own: one of them may
// have no unsigned sale, so the sales file cannot show it.
func WriteOutagesCSV(w io.Writer, outages []data.SigningOutageExport) error {
	if _, err := io.WriteString(w, UTF8BOM); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"outage_id", "started_at", "ended_at", "duration_seconds", "reason", "unsigned_count"}); err != nil {
		return err
	}
	for _, o := range outages {
		end, length := "", ""
		if o.EndedAt != nil {
			end = *o.EndedAt
		}
		if o.DurationSeconds != nil {
			length = itoa(*o.DurationSeconds)
		}
		if err := cw.Write([]string{CSVSafe(o.ID), o.StartedAt, end, length, CSVSafe(o.Reason), itoa(int64(o.UnsignedCount))}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Columns are the CSV columns, in order; they are also the JSON keys of a sale.
var Columns = []string{
	"sale_id", "receipt_no", "sold_at", "total_minor", "currency",
	"reason_code", "reason", "outage_id", "exported_at", "sent_at",
}

// Sale is one JSON row: snake_case, ISO-8601 times, amounts as integer minor
// units plus a currency. No customer or card data.
type Sale struct {
	SaleID     string `json:"sale_id"`
	ReceiptNo  string `json:"receipt_no"`
	SoldAt     string `json:"sold_at"`
	TotalMinor int64  `json:"total_minor"`
	Currency   string `json:"currency"`
	ReasonCode string `json:"reason_code"`
	Reason     string `json:"reason"`
	OutageID   string `json:"outage_id"`
	ExportedAt string `json:"exported_at"`
	SentAt     string `json:"sent_at"`
}

// Payload is the JSON document of an export page and of one sent batch.
type Payload struct {
	Version     string `json:"version"`
	GeneratedAt string `json:"generated_at"`
	BatchID     string `json:"batch_id,omitempty"`
	Sales       []Sale `json:"sales"`
}

// ToSale maps a repository row to its export shape.
func ToSale(r data.UnsignedSaleRow) Sale {
	return Sale{
		SaleID: r.SaleID, ReceiptNo: r.ReceiptNo, SoldAt: r.SoldAt,
		TotalMinor: r.Total.Minor(), Currency: r.Currency,
		ReasonCode: r.ReasonCode, Reason: r.Reason, OutageID: r.OutageID,
		ExportedAt: r.ExportedAt, SentAt: r.SentAt,
	}
}

// BuildPayload wraps rows in the versioned document.
func BuildPayload(batchID string, rows []data.UnsignedSaleRow, now time.Time) Payload {
	p := Payload{Version: Version, GeneratedAt: now.UTC().Format(time.RFC3339), BatchID: batchID, Sales: make([]Sale, 0, len(rows))}
	for _, r := range rows {
		p.Sales = append(p.Sales, ToSale(r))
	}
	return p
}

// MarshalPayload is the one place the JSON bytes are made (export and send).
func MarshalPayload(p Payload) ([]byte, error) { return json.Marshal(p) }

// CSVSafe makes a text cell safe against spreadsheet formula injection: a cell
// that starts with = + - @ tab or CR gets a leading apostrophe.
func CSVSafe(field string) string {
	if field == "" {
		return field
	}
	switch field[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + field
	}
	return field
}

// UTF8BOM is written first so a spreadsheet opens the file as UTF-8.
const UTF8BOM = "\xef\xbb\xbf"

// WriteCSVHeader writes the BOM and the header row.
func WriteCSVHeader(w io.Writer) (*csv.Writer, error) {
	if _, err := io.WriteString(w, UTF8BOM); err != nil {
		return nil, err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(Columns); err != nil {
		return nil, err
	}
	return cw, nil
}

// WriteCSVRows appends rows; text cells are formula-safe, the amount is plain
// integer minor units.
func WriteCSVRows(cw *csv.Writer, rows []data.UnsignedSaleRow) error {
	for _, r := range rows {
		s := ToSale(r)
		rec := []string{
			CSVSafe(s.SaleID), CSVSafe(s.ReceiptNo), s.SoldAt, itoa(s.TotalMinor), CSVSafe(s.Currency),
			CSVSafe(s.ReasonCode), CSVSafe(s.Reason), CSVSafe(s.OutageID), s.ExportedAt, s.SentAt,
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
