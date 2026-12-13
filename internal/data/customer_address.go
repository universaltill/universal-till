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
// reader has moved over; migration 154 folded the old values once.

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

// OneLine is the whole address on one line (company not included).
func (a CustomerAddress) OneLine() string {
	return strings.ReplaceAll(a.Text(true), "\n", ", ")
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
// migration 154 applied.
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

// Customer address kinds: the stored value "address" is the Delivery address.
const (
	AddressKindAddress = "address"
	AddressKindBilling = "billing"
)

// maxAddressRowsPerCustomer bounds one customer's address rows (history included).
const maxAddressRowsPerCustomer = 200

var (
	ErrAddressInvalid  = errors.New("customer address: invalid")
	ErrAddressNotFound = errors.New("customer address: not found")
	ErrAddressTooMany  = errors.New("customer address: too many addresses for this customer")
)

// AddressFieldError names the field that was refused (line1, address_value,
// phone, instructions, vat_number, contact).
type AddressFieldError struct{ Field string }

func (e *AddressFieldError) Error() string { return "customer address: invalid " + e.Field }
func (e *AddressFieldError) Unwrap() error { return ErrAddressInvalid }

// AddressInput is what the add and edit address forms send: the kind, the
// standard address, the extras of that kind (Delivery: phone, instructions;
// Billing: VAT number, contact) and, for a Delivery address, "also use for
// billing".
type AddressInput struct {
	Kind         string
	Addr         CustomerAddress
	Phone        string // Delivery
	Instructions string // Delivery
	VATNumber    string // Billing
	Contact      string // Billing
	AlsoBilling  bool   // Delivery only
}

// Clean validates and trims; extras of the other kind are dropped.
func (in AddressInput) Clean() (AddressInput, error) {
	out := AddressInput{Kind: in.Kind}
	if in.Kind != AddressKindAddress && in.Kind != AddressKindBilling {
		return out, &AddressFieldError{"kind"}
	}
	a, ok := in.Addr.clean()
	if !ok {
		return out, &AddressFieldError{"address"}
	}
	if a.Line1 == "" {
		return out, &AddressFieldError{"line1"}
	}
	out.Addr = a
	if in.Kind == AddressKindAddress {
		out.AlsoBilling = in.AlsoBilling
		phone := strings.TrimSpace(in.Phone)
		if phone != "" && !validCustomerPhone(phone) {
			return out, &AddressFieldError{"phone"}
		}
		out.Phone = phone
		ins := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(in.Instructions, "\r\n", "\n"), "\r", ""))
		if !utf8.ValidString(ins) || utf8.RuneCountInString(ins) > maxCustomerDelivery || strings.ContainsRune(ins, 0) {
			return out, &AddressFieldError{"instructions"}
		}
		out.Instructions = ins
		return out, nil
	}
	// VAT number: letters, digits and the usual separators, stored upper case.
	vat := strings.ToUpper(strings.TrimSpace(in.VATNumber))
	if !utf8.ValidString(vat) || utf8.RuneCountInString(vat) > maxCustomerVAT || strings.Trim(vat, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 .-/") != "" {
		return out, &AddressFieldError{"vat_number"}
	}
	out.VATNumber = vat
	c := strings.TrimSpace(in.Contact)
	if !utf8.ValidString(c) || utf8.RuneCountInString(c) > maxCustomerCompany || strings.ContainsAny(c, "\r\n\x00") {
		return out, &AddressFieldError{"contact"}
	}
	out.Contact = c
	return out, nil
}

// CustomerAddressRow is one stored address with its validity: ValidTo is ""
// for the current one. An ID "" row is old free text read as an address (an
// importer's customer): shown, not editable.
type CustomerAddressRow struct {
	ID, Kind            string
	Address             CustomerAddress
	Phone, Instructions string
	VATNumber, Contact  string
	ValidFrom, ValidTo  string
	Orders              int // sales that used this row
}

// Extras is true when the row carries a phone, instructions, VAT number or contact.
func (r CustomerAddressRow) Extras() bool {
	return r.Phone != "" || r.Instructions != "" || r.VATNumber != "" || r.Contact != ""
}

// Line is the address as one short line (history rows, the "Replaces" chip).
func (r CustomerAddressRow) Line() string {
	var out []string
	for _, v := range []string{r.Address.Line1, r.Address.Line2, r.Address.City, r.Address.Postcode} {
		if v != "" {
			out = append(out, v)
		}
	}
	return strings.Join(out, ", ")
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

const addressCols = `id, kind, COALESCE(company,''), COALESCE(line1,''), COALESCE(line2,''), COALESCE(line3,''), COALESCE(line4,''), COALESCE(postcode,''), COALESCE(city,''), COALESCE(region,''), COALESCE(country,''), COALESCE(phone,''), COALESCE(instructions,''), COALESCE(vat_number,''), COALESCE(contact,''), valid_from, COALESCE(valid_to,'')`

func scanAddressRow(sc interface{ Scan(...any) error }, extra ...any) (CustomerAddressRow, error) {
	var r CustomerAddressRow
	a := &r.Address
	dest := append([]any{&r.ID, &r.Kind, &a.Company, &a.Line1, &a.Line2, &a.Line3, &a.Line4, &a.Postcode, &a.City, &a.Region, &a.Country,
		&r.Phone, &r.Instructions, &r.VATNumber, &r.Contact, &r.ValidFrom, &r.ValidTo}, extra...)
	err := sc.Scan(dest...)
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

// loadCurrentAddresses reads the current Delivery and Billing rows. A customer
// without a stored row but with old free text (an importer) reads as a row
// with no ID (line 1 + line 2).
func loadCurrentAddresses(ctx context.Context, q addressQuerier, id string) (delivery, billing CustomerAddressRow, err error) {
	delivery, _, err = currentAddress(ctx, q, id, AddressKindAddress)
	if err != nil {
		return
	}
	billing, _, err = currentAddress(ctx, q, id, AddressKindBilling)
	if err != nil || delivery.ID != "" {
		return
	}
	var legacyAddr, legacyPC string
	if err = q.QueryRowContext(ctx, `SELECT COALESCE(address,''), COALESCE(postcode,'') FROM customers WHERE id = ?`, id).Scan(&legacyAddr, &legacyPC); err != nil {
		return
	}
	if legacyAddr != "" || legacyPC != "" {
		delivery = CustomerAddressRow{Kind: AddressKindAddress, Address: fromLegacyText(legacyAddr, legacyPC)}
	}
	return
}

func insertAddressRow(ctx context.Context, tx *sql.Tx, customerID, kind string, a CustomerAddress, phone, instructions, vat, contact, now string) (string, error) {
	id := newAddressID()
	_, err := tx.ExecContext(ctx, `INSERT INTO customer_address (id, customer_id, kind, company, line1, line2, line3, line4, postcode, city, region, country, phone, instructions, vat_number, contact, valid_from, created_at, updated_at, rev, sync_state)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 'local')`, id, customerID, kind, nullIfEmpty(a.Company), nullIfEmpty(a.Line1), nullIfEmpty(a.Line2), nullIfEmpty(a.Line3), nullIfEmpty(a.Line4),
		nullIfEmpty(a.Postcode), nullIfEmpty(a.City), nullIfEmpty(a.Region), nullIfEmpty(a.Country), nullIfEmpty(phone), nullIfEmpty(instructions), nullIfEmpty(vat), nullIfEmpty(contact), now, now, now)
	return id, err
}

// closeCurrentAddress moves the current row of a kind to history. It returns
// the closed row (ok false when there was none).
func closeCurrentAddress(ctx context.Context, tx *sql.Tx, customerID, kind, now string) (CustomerAddressRow, bool, error) {
	cur, ok, err := currentAddress(ctx, tx, customerID, kind)
	if err != nil || !ok {
		return cur, false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE customer_address SET valid_to = ?, updated_at = ?, rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`, now, now, cur.ID)
	return cur, true, err
}

// addAddress stores a new current address of in.Kind; the old current one of
// that kind moves to history. A Delivery address with AlsoBilling replaces the
// Billing address too (a copy that keeps the old VAT number and contact).
func addAddress(ctx context.Context, tx *sql.Tx, customerID string, in AddressInput, now string) (id string, replaced bool, err error) {
	var n int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM customer_address WHERE customer_id = ?`, customerID).Scan(&n); err != nil {
		return
	}
	if n >= maxAddressRowsPerCustomer {
		return "", false, ErrAddressTooMany
	}
	_, replaced, err = closeCurrentAddress(ctx, tx, customerID, in.Kind, now)
	if err != nil {
		return
	}
	if id, err = insertAddressRow(ctx, tx, customerID, in.Kind, in.Addr, in.Phone, in.Instructions, in.VATNumber, in.Contact, now); err != nil {
		return
	}
	if in.Kind == AddressKindAddress && in.AlsoBilling {
		old, _, cerr := closeCurrentAddress(ctx, tx, customerID, AddressKindBilling, now)
		if cerr != nil {
			return "", replaced, cerr
		}
		if _, err = insertAddressRow(ctx, tx, customerID, AddressKindBilling, in.Addr, "", "", old.VATNumber, old.Contact, now); err != nil {
			return
		}
	}
	err = mirrorLegacyAddress(ctx, tx, customerID)
	return
}

// mirrorLegacyAddress keeps customers.address and customers.postcode (the
// importers' match key and the caller screen read them) equal to the current
// Delivery address.
func mirrorLegacyAddress(ctx context.Context, tx *sql.Tx, customerID string) error {
	cur, ok, err := currentAddress(ctx, tx, customerID, AddressKindAddress)
	if err != nil {
		return err
	}
	text, pc := "", ""
	if ok {
		text, pc = cur.Address.Text(false), cur.Address.Postcode
	}
	_, err = tx.ExecContext(ctx, `UPDATE customers SET address = ?, postcode = ? WHERE id = ?`, nullIfEmpty(text), nullIfEmpty(pc), customerID)
	return err
}

func touchCustomer(ctx context.Context, tx *sql.Tx, customerID, now string) error {
	_, err := tx.ExecContext(ctx, `UPDATE customers SET updated_at = ?, rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ? AND name <> ''`, now, customerID)
	return err
}

// AddCustomerAddress adds an address: it becomes the current one of its kind
// and the previous current one moves to history. Returns the new row's id.
func (r *POSRepo) AddCustomerAddress(ctx context.Context, customerID string, in AddressInput, actorID string) (string, error) {
	in, err := in.Clean()
	if err != nil {
		return "", err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM customers WHERE id = ? AND name <> ''`, customerID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrCustomerNotFound
		}
		return "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id, replaced, err := addAddress(ctx, tx, customerID, in, now)
	if err != nil {
		return "", fmt.Errorf("add customer address: %w", err)
	}
	if err := touchCustomer(ctx, tx, customerID, now); err != nil {
		return "", err
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", customerID, "customer_address_added", map[string]any{"kind": in.Kind, "replaced": replaced, "also_billing": in.AlsoBilling}, now, ""); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// EditCustomerAddress fixes the current address row in place (a typo). The row
// keeps its history; only a current row can be edited.
func (r *POSRepo) EditCustomerAddress(ctx context.Context, customerID, addressID string, in AddressInput, actorID string) error {
	in, err := in.Clean()
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := scanAddressRow(tx.QueryRowContext(ctx, `SELECT `+addressCols+` FROM customer_address WHERE id = ? AND customer_id = ? AND valid_to IS NULL`, addressID, customerID))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAddressNotFound
	}
	if err != nil {
		return err
	}
	in.Kind = cur.Kind // the type of an address does not change
	if in, err = in.Clean(); err != nil {
		return err
	}
	var changed []string
	for _, p := range []struct {
		n    string
		same bool
	}{{"address", cur.Address == in.Addr}, {"phone", cur.Phone == in.Phone}, {"instructions", cur.Instructions == in.Instructions},
		{"vat_number", cur.VATNumber == in.VATNumber}, {"contact", cur.Contact == in.Contact}} {
		if !p.same {
			changed = append(changed, p.n)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	a := in.Addr
	if _, err := tx.ExecContext(ctx, `UPDATE customer_address SET company = ?, line1 = ?, line2 = ?, line3 = ?, line4 = ?, postcode = ?, city = ?, region = ?, country = ?,
 phone = ?, instructions = ?, vat_number = ?, contact = ?, updated_at = ?, rev = rev + 1,
 sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ?`,
		nullIfEmpty(a.Company), nullIfEmpty(a.Line1), nullIfEmpty(a.Line2), nullIfEmpty(a.Line3), nullIfEmpty(a.Line4), nullIfEmpty(a.Postcode), nullIfEmpty(a.City), nullIfEmpty(a.Region), nullIfEmpty(a.Country),
		nullIfEmpty(in.Phone), nullIfEmpty(in.Instructions), nullIfEmpty(in.VATNumber), nullIfEmpty(in.Contact), now, addressID); err != nil {
		return fmt.Errorf("edit customer address: %w", err)
	}
	if err := mirrorLegacyAddress(ctx, tx, customerID); err != nil {
		return err
	}
	if err := touchCustomer(ctx, tx, customerID, now); err != nil {
		return err
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", customerID, "customer_address_edited", map[string]any{"kind": cur.Kind, "fields": changed}, now, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteCustomerAddress takes the current address out of use: it moves to
// history (past orders keep it); nothing is destroyed.
func (r *POSRepo) DeleteCustomerAddress(ctx context.Context, customerID, addressID, actorID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var kind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM customer_address WHERE id = ? AND customer_id = ? AND valid_to IS NULL`, addressID, customerID).Scan(&kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAddressNotFound
		}
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, _, err := closeCurrentAddress(ctx, tx, customerID, kind, now); err != nil {
		return err
	}
	if err := mirrorLegacyAddress(ctx, tx, customerID); err != nil {
		return err
	}
	if err := touchCustomer(ctx, tx, customerID, now); err != nil {
		return err
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", customerID, "customer_address_deleted", map[string]any{"kind": kind}, now, ""); err != nil {
		return err
	}
	return tx.Commit()
}

// CustomerAddressHistory lists a customer's address rows, newest first, with
// the number of sales that used each. kind "" means both kinds.
func (r *POSRepo) CustomerAddressHistory(ctx context.Context, customerID, kind string) ([]CustomerAddressRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+addressCols+`,
  (SELECT COUNT(*) FROM sale_customer_address s WHERE s.address_id = customer_address.id OR s.billing_address_id = customer_address.id)
FROM customer_address WHERE customer_id = ? AND (? = '' OR kind = ?) ORDER BY valid_from DESC, created_at DESC`, customerID, kind, kind)
	if err != nil {
		return nil, fmt.Errorf("customer address history: %w", err)
	}
	defer rows.Close()
	var out []CustomerAddressRow
	for rows.Next() {
		var orders int
		x, err := scanAddressRow(rows, &orders)
		if err != nil {
			return nil, err
		}
		x.Orders = orders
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
 (SELECT id FROM customer_address WHERE customer_id = ? AND kind = 'billing' AND valid_to IS NULL), ?)`,
		saleID, customerID, customerID, customerID, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}
