package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// The standard address shape (owner decision 2026-12-12): company, line1..line4,
// postcode, city, region, country (ISO alpha-2). Customers carry three of them
// (main, billing, delivery). The old free-text address / billing_address /
// delivery_address columns stay written (derived, line per line) until every
// reader has moved over; migration 152 folded the old values once.

// CustomerAddress is one address in the standard shape.
type CustomerAddress struct {
	Company, Line1, Line2, Line3, Line4, Postcode, City, Region, Country string
}

// IsZero is true when nothing is filled in.
func (a CustomerAddress) IsZero() bool { return a == CustomerAddress{} }

// HasExtraLines: lines 3 or 4 hold a value (the form opens them already).
func (a CustomerAddress) HasExtraLines() bool { return a.Line3 != "" || a.Line4 != "" }

// Text is the printable address: the lines, then city, region, and the
// postcode when withPostcode. The company is not part of it.
func (a CustomerAddress) Text(withPostcode bool) string {
	var out []string
	for _, v := range []string{a.Line1, a.Line2, a.Line3, a.Line4, a.City, a.Region} {
		if v != "" {
			out = append(out, v)
		}
	}
	if withPostcode && a.Postcode != "" {
		out = append(out, a.Postcode)
	}
	return strings.Join(out, "\n")
}

const (
	maxAddressLine     = 200
	maxAddressRegion   = 80
	maxAddressCity     = 80
	maxAddressPostcode = 16
)

// clean trims every value and refuses line breaks, bad UTF-8 and over-long
// values. It returns false on a bad value.
func (a CustomerAddress) clean() (CustomerAddress, bool) {
	ok := true
	one := func(v string, max int) string {
		v = strings.TrimSpace(v)
		if !utf8.ValidString(v) || utf8.RuneCountInString(v) > max || strings.ContainsAny(v, "\r\n\x00") {
			ok = false
		}
		return v
	}
	out := CustomerAddress{
		Company: one(a.Company, maxCustomerCompany), Line1: one(a.Line1, maxAddressLine), Line2: one(a.Line2, maxAddressLine),
		Line3: one(a.Line3, maxAddressLine), Line4: one(a.Line4, maxAddressLine), Postcode: one(a.Postcode, maxAddressPostcode),
		City: one(a.City, maxAddressCity), Region: one(a.Region, maxAddressRegion),
	}
	c := strings.ToUpper(strings.TrimSpace(a.Country))
	if c != "" && (len(c) != 2 || strings.Trim(c, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
		ok = false
	}
	out.Country = c
	return out, ok
}

// fromLegacyText builds the standard address out of an old free-text address:
// the first line is line 1, the rest (joined by ", ") line 2. The same rule
// migration 152 applied.
func fromLegacyText(text, postcode string) CustomerAddress {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	a := CustomerAddress{Postcode: postcode}
	if i := strings.Index(text, "\n"); i >= 0 {
		a.Line1 = strings.TrimSpace(text[:i])
		a.Line2 = strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(text[i+1:]), "\n", " , ")), " ")
		a.Line2 = strings.ReplaceAll(a.Line2, " , ", ", ")
	} else {
		a.Line1 = text
	}
	return a
}

// Map is the address as the shared address form reads it.
func (a CustomerAddress) Map() map[string]string {
	return map[string]string{"company": a.Company, "line1": a.Line1, "line2": a.Line2, "line3": a.Line3, "line4": a.Line4,
		"postcode": a.Postcode, "city": a.City, "region": a.Region, "country": a.Country}
}

// Customer address kinds.
const (
	AddressKindAddress = "address"
	AddressKindBilling = "billing"
)

// CustomerAddressRow is one stored address with its validity: ValidTo is ""
// for the current one.
type CustomerAddressRow struct {
	ID, Kind           string
	Address            CustomerAddress
	ValidFrom, ValidTo string
	Orders             int // sales that used this row
}

func newAddressID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type addressQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

const addressCols = `id, kind, COALESCE(company,''), COALESCE(line1,''), COALESCE(line2,''), COALESCE(line3,''), COALESCE(line4,''), COALESCE(postcode,''), COALESCE(city,''), COALESCE(region,''), COALESCE(country,''), valid_from, COALESCE(valid_to,'')`

func scanAddressRow(sc interface{ Scan(...any) error }) (CustomerAddressRow, error) {
	var r CustomerAddressRow
	a := &r.Address
	err := sc.Scan(&r.ID, &r.Kind, &a.Company, &a.Line1, &a.Line2, &a.Line3, &a.Line4, &a.Postcode, &a.City, &a.Region, &a.Country, &r.ValidFrom, &r.ValidTo)
	return r, err
}

// currentAddress returns the customer's current row of a kind (ok false when none).
func currentAddress(ctx context.Context, q addressQuerier, customerID, kind string) (CustomerAddressRow, bool, error) {
	r, err := scanAddressRow(q.QueryRowContext(ctx, `SELECT `+addressCols+` FROM customer_address WHERE customer_id = ? AND kind = ? AND valid_to IS NULL`, customerID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return CustomerAddressRow{}, false, nil
	}
	return r, err == nil, err
}

// loadCustomerAddresses reads the current Address and Billing address. A
// customer without a stored row but with old free text (an importer) reads as
// line 1 + line 2.
func loadCustomerAddresses(ctx context.Context, q addressQuerier, id string) (main, billing CustomerAddress, err error) {
	if r, ok, e := currentAddress(ctx, q, id, AddressKindAddress); e != nil {
		return main, billing, e
	} else if ok {
		main = r.Address
	}
	if r, ok, e := currentAddress(ctx, q, id, AddressKindBilling); e != nil {
		return main, billing, e
	} else if ok {
		billing = r.Address
	}
	if !main.IsZero() && !billing.IsZero() {
		return main, billing, nil
	}
	var legacyAddr, legacyPC, legacyBill, legacyCo string
	if e := q.QueryRowContext(ctx, `SELECT COALESCE(address,''), COALESCE(postcode,''), COALESCE(billing_address,''), COALESCE(company_name,'') FROM customers WHERE id = ?`, id).Scan(&legacyAddr, &legacyPC, &legacyBill, &legacyCo); e != nil {
		return main, billing, e
	}
	if main.IsZero() && (legacyAddr != "" || legacyPC != "") {
		main = fromLegacyText(legacyAddr, legacyPC)
	}
	if billing.IsZero() && (legacyBill != "" || legacyCo != "") {
		billing = fromLegacyText(legacyBill, "")
		billing.Company = legacyCo
	}
	return main, billing, nil
}

// applyCustomerAddress stores a new value of one kind. When moved, the current
// row is closed (valid_to) and a new current row opened; otherwise the current
// row is corrected in place. An unchanged value writes nothing. A cleared
// value closes the current row (history keeps it). Returns whether anything
// changed.
func applyCustomerAddress(ctx context.Context, tx *sql.Tx, customerID, kind string, na CustomerAddress, moved bool, now string) (bool, error) {
	cur, ok, err := currentAddress(ctx, tx, customerID, kind)
	if err != nil {
		return false, err
	}
	if ok && cur.Address == na {
		return false, nil
	}
	if !ok && na.IsZero() {
		return false, nil
	}
	insert := func() error {
		_, err := tx.ExecContext(ctx, `INSERT INTO customer_address (id, customer_id, kind, company, line1, line2, line3, line4, postcode, city, region, country, valid_from, created_at, updated_at, rev, sync_state)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 'local')`, newAddressID(), customerID, kind, nullIfEmpty(na.Company), nullIfEmpty(na.Line1), nullIfEmpty(na.Line2), nullIfEmpty(na.Line3), nullIfEmpty(na.Line4),
			nullIfEmpty(na.Postcode), nullIfEmpty(na.City), nullIfEmpty(na.Region), nullIfEmpty(na.Country), now, now, now)
		return err
	}
	switch {
	case !ok:
		return true, insert()
	case na.IsZero() || moved:
		if _, err := tx.ExecContext(ctx, `UPDATE customer_address SET valid_to = ?, updated_at = ?, rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`, now, now, cur.ID); err != nil {
			return false, err
		}
		if na.IsZero() {
			return true, nil
		}
		return true, insert()
	default:
		_, err := tx.ExecContext(ctx, `UPDATE customer_address SET company = ?, line1 = ?, line2 = ?, line3 = ?, line4 = ?, postcode = ?, city = ?, region = ?, country = ?, updated_at = ?, rev = rev + 1,
 sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`,
			nullIfEmpty(na.Company), nullIfEmpty(na.Line1), nullIfEmpty(na.Line2), nullIfEmpty(na.Line3), nullIfEmpty(na.Line4), nullIfEmpty(na.Postcode), nullIfEmpty(na.City), nullIfEmpty(na.Region), nullIfEmpty(na.Country), now, cur.ID)
		return true, err
	}
}

// CustomerAddressHistory lists a customer's address rows of a kind, newest
// first, with the number of sales that used each.
func (r *POSRepo) CustomerAddressHistory(ctx context.Context, customerID, kind string) ([]CustomerAddressRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+addressCols+`,
  (SELECT COUNT(*) FROM sale_customer_address s WHERE s.address_id = customer_address.id OR s.billing_address_id = customer_address.id)
FROM customer_address WHERE customer_id = ? AND kind = ? ORDER BY valid_from DESC, created_at DESC`, customerID, kind)
	if err != nil {
		return nil, fmt.Errorf("customer address history: %w", err)
	}
	defer rows.Close()
	var out []CustomerAddressRow
	for rows.Next() {
		var x CustomerAddressRow
		a := &x.Address
		if err := rows.Scan(&x.ID, &x.Kind, &a.Company, &a.Line1, &a.Line2, &a.Line3, &a.Line4, &a.Postcode, &a.City, &a.Region, &a.Country, &x.ValidFrom, &x.ValidTo, &x.Orders); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// recordSaleAddress remembers which address rows a sale used (called in the
// sale's own transaction when it has a customer).
func recordSaleAddress(ctx context.Context, ex interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, saleID, customerID string) error {
	_, err := ex.ExecContext(ctx, `INSERT OR IGNORE INTO sale_customer_address (sale_id, customer_id, address_id, billing_address_id, created_at)
VALUES (?, ?, (SELECT id FROM customer_address WHERE customer_id = ? AND kind = 'address' AND valid_to IS NULL),
 CASE WHEN (SELECT billing_same FROM customers WHERE id = ?) = 1 THEN NULL
      ELSE (SELECT id FROM customer_address WHERE customer_id = ? AND kind = 'billing' AND valid_to IS NULL) END, ?)`,
		saleID, customerID, customerID, customerID, customerID, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}
