package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/phonenumber"
)

// Add, edit and remove a customer by hand (ut-docs#8120, slice 1). All SQL for
// the writes lives here. The main or standalone till is the only writer (the
// pages check that); a hand entry always wins over a later import (the import
// fills only empty fields). Rows carry rev and sync_state so a paid shop's
// cloud copy can follow (ADR-0255); nothing here waits on the network.

var (
	// ErrCustomerInvalid: a field failed validation; Field names it
	// ("name", "phone", "email", "address", "postcode").
	ErrCustomerInvalid = errors.New("customer: invalid field")
	// ErrCustomerChanged: the row changed since the form was opened.
	ErrCustomerChanged = errors.New("customer changed since it was opened")
)

// CustomerFieldError says which field was refused.
type CustomerFieldError struct{ Field string }

func (e *CustomerFieldError) Error() string { return "customer: invalid " + e.Field }
func (e *CustomerFieldError) Unwrap() error { return ErrCustomerInvalid }

// CustomerInput is the general information of a customer: what the Add and
// Edit customer form holds. Addresses are added, edited and deleted on their
// own (AddCustomerAddress, EditCustomerAddress, DeleteCustomerAddress); a new
// customer may carry one first address.
type CustomerInput struct {
	Name, Phone, Email string
	MarketingConsent   bool
	// Address is the optional first address of a new customer (ignored by an edit).
	Address *AddressInput
}

const (
	maxCustomerName     = 200
	maxCustomerPhone    = 40
	maxCustomerEmail    = 254
	maxCustomerCompany  = 200
	maxCustomerVAT      = 20
	maxCustomerDelivery = 1000 // delivery instructions
	// Customer sources.
	CustomerSourceManual     = "manual"
	CustomerSourceSaleScreen = "sale_screen"
)

// Clean trims and validates the general information (and the first address
// when there is one); the first bad field is returned.
func (in CustomerInput) Clean() (CustomerInput, error) {
	out := CustomerInput{MarketingConsent: in.MarketingConsent}
	name, err := CheckSingleLineName(strings.TrimSpace(in.Name))
	if err != nil || name == "" || utf8.RuneCountInString(name) > maxCustomerName {
		return out, &CustomerFieldError{"name"}
	}
	out.Name = name
	phone := strings.TrimSpace(in.Phone)
	if phone != "" {
		if !validCustomerPhone(phone) {
			return out, &CustomerFieldError{"phone"}
		}
	}
	out.Phone = phone
	email := strings.TrimSpace(in.Email)
	if email != "" {
		a, err := mail.ParseAddress(email)
		if err != nil || a.Address != email || len(email) > maxCustomerEmail || strings.ContainsAny(email, " \t\r\n") || !strings.Contains(email[strings.LastIndex(email, "@"):], ".") {
			return out, &CustomerFieldError{"email"}
		}
	}
	out.Email = email
	if in.Address != nil {
		a, err := in.Address.Clean()
		if err != nil {
			return out, err
		}
		out.Address = &a
	}
	return out, nil
}

func validCustomerPhone(phone string) bool {
	return utf8.ValidString(phone) && utf8.RuneCountInString(phone) <= maxCustomerPhone && phonenumber.Digits(phone) != "" && strings.Trim(phone, "0123456789+()-. ") == ""
}

// DuplicateHit is a customer a new or edited one may be the same as.
type DuplicateHit struct {
	ID, Name, PhoneTail string
}

// FindCustomerDuplicates lists live customers that share the input's email or
// phone (a name match alone is never a duplicate). excludeID is the customer
// being edited.
func (r *POSRepo) FindCustomerDuplicates(ctx context.Context, in CustomerInput, excludeID string) ([]DuplicateHit, error) {
	imp := &CustomerImportRepo{}
	region, err := imp.Region(ctx, r.db)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	var order []string
	add := func(found []string, err error) error {
		if err != nil {
			return err
		}
		for _, id := range found {
			if id != excludeID && !ids[id] {
				ids[id] = true
				order = append(order, id)
			}
		}
		return nil
	}
	if in.Email != "" {
		if err := add(imp.FindByEmail(ctx, r.db, in.Email)); err != nil {
			return nil, err
		}
	}
	if key := PhoneKey(in.Phone, region); in.Phone != "" && key != "" {
		if err := add(imp.FindByPhone(ctx, r.db, key, nil)); err != nil {
			return nil, err
		}
	}
	var out []DuplicateHit
	for _, id := range order {
		var name, phone string
		if err := r.db.QueryRowContext(ctx, `SELECT name, COALESCE(phone,'') FROM customers WHERE id = ? AND name <> ''`, id).Scan(&name, &phone); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		out = append(out, DuplicateHit{ID: id, Name: name, PhoneTail: phoneTail(phone)})
	}
	return out, nil
}

// phoneTail is the last three digits, for showing a match without the number.
func phoneTail(phone string) string {
	d := phonenumber.Digits(phone)
	if len(d) <= 3 {
		return d
	}
	return "…" + d[len(d)-3:]
}

// CreateCustomer inserts a customer typed by hand (with an optional first
// address) and returns its id. The audit row names the fields that were
// filled, never their values.
func (r *POSRepo) CreateCustomer(ctx context.Context, in CustomerInput, actorID, source string) (string, error) {
	return r.createCustomer(ctx, in, actorID, source, "")
}

// CreateCustomerForRequest is CreateCustomer for a change request from my.
// (ADR-0276): the request id and the new customer id are written in the same
// transaction, so the same request delivered again returns the customer it
// already created instead of creating a second one.
func (r *POSRepo) CreateCustomerForRequest(ctx context.Context, in CustomerInput, actorID, source, requestID string) (string, error) {
	if requestID == "" {
		return "", errors.New("customer create: empty request id")
	}
	return r.createCustomer(ctx, in, actorID, source, requestID)
}

func (r *POSRepo) createCustomer(ctx context.Context, in CustomerInput, actorID, source, requestID string) (string, error) {
	in, err := in.Clean()
	if err != nil {
		return "", err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if requestID != "" {
		var done string
		err := tx.QueryRowContext(ctx, `SELECT customer_id FROM customer_cloud_requests WHERE request_id = ?`, requestID).Scan(&done)
		if err == nil {
			return done, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("customer create request: %w", err)
		}
	}
	imp := &CustomerImportRepo{}
	region, err := imp.Region(ctx, tx)
	if err != nil {
		return "", err
	}
	id, err := imp.Create(ctx, tx, CustomerFields{Name: in.Name, Email: in.Email, Phone: in.Phone}, region)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano) // nanoseconds: updated_at is the edit-conflict token
	consentAt := any(nil)
	if in.MarketingConsent {
		consentAt = now
	}
	if _, err := tx.ExecContext(ctx, `UPDATE customers SET marketing_consent = ?, marketing_consent_at = ?, updated_at = ?, source = ?, rev = 1, sync_state = 'local' WHERE id = ?`,
		b2i(in.MarketingConsent), consentAt, now, source, id); err != nil {
		return "", fmt.Errorf("customer create: %w", err)
	}
	fields := filledFields(in)
	if in.Address != nil {
		if _, _, err := addAddress(ctx, tx, id, *in.Address, now); err != nil {
			return "", fmt.Errorf("customer create address: %w", err)
		}
		fields = append(fields, in.Address.Kind+"_address")
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_created", map[string]any{"fields": fields}, now, ""); err != nil {
		return "", err
	}
	if in.MarketingConsent {
		if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_consent_changed", map[string]any{"marketing_consent": true}, now, ""); err != nil {
			return "", err
		}
	}
	if requestID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO customer_cloud_requests (request_id, customer_id, created_at) VALUES (?, ?, ?)`, requestID, id, now); err != nil {
			return "", fmt.Errorf("customer create request: %w", err)
		}
	}
	return id, tx.Commit()
}

func filledFields(in CustomerInput) []string {
	var f []string
	for _, p := range []struct{ n, v string }{{"name", in.Name}, {"phone", in.Phone}, {"email", in.Email}} {
		if p.v != "" {
			f = append(f, p.n)
		}
	}
	return f
}

// UpdateCustomer saves an edit of the general information only (name, phone,
// email, offers tick). expectedUpdatedAt is the updated_at the form was opened
// with ("" for a legacy row that has none); a different stored value means
// someone else saved first and returns ErrCustomerChanged with nothing written.
func (r *POSRepo) UpdateCustomer(ctx context.Context, id string, in CustomerInput, expectedUpdatedAt, actorID string) error {
	in, err := in.Clean()
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var cur CustomerInput
	var email, phone, upd sql.NullString
	var consent int
	err = tx.QueryRowContext(ctx, `SELECT name, email, phone, marketing_consent, updated_at FROM customers WHERE id = ? AND name <> ''`, id).
		Scan(&cur.Name, &email, &phone, &consent, &upd)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCustomerNotFound
	}
	if err != nil {
		return fmt.Errorf("customer update: %w", err)
	}
	if upd.String != expectedUpdatedAt {
		return ErrCustomerChanged
	}
	imp := &CustomerImportRepo{}
	region, err := imp.Region(ctx, tx)
	if err != nil {
		return err
	}
	cur.Email, cur.Phone = email.String, phone.String
	var changed []string
	for _, p := range []struct {
		n    string
		same bool
	}{{"name", cur.Name == in.Name}, {"phone", cur.Phone == in.Phone}, {"email", cur.Email == in.Email}} {
		if !p.same {
			changed = append(changed, p.n)
		}
	}
	consentChanged := (consent == 1) != in.MarketingConsent
	if len(changed) == 0 && !consentChanged {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	consentAt := any(nil)
	if in.MarketingConsent {
		consentAt = now
		if consent == 1 { // unchanged tick keeps its date
			var old sql.NullString
			_ = tx.QueryRowContext(ctx, `SELECT marketing_consent_at FROM customers WHERE id = ?`, id).Scan(&old)
			if old.Valid {
				consentAt = old.String
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE customers SET name = ?, phone = ?, phone_e164 = ?, email = ?,
  marketing_consent = ?, marketing_consent_at = ?, updated_at = ?, rev = rev + 1,
  sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END
WHERE id = ? AND name <> ''`,
		in.Name, nullIfEmpty(in.Phone), phoneE164Value(in.Phone, region), nullIfEmpty(in.Email),
		b2i(in.MarketingConsent), consentAt, now, id); err != nil {
		return fmt.Errorf("customer update: %w", err)
	}
	if len(changed) > 0 {
		if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_updated", map[string]any{"fields": changed}, now, ""); err != nil {
			return err
		}
	}
	if consentChanged {
		if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_consent_changed", map[string]any{"marketing_consent": in.MarketingConsent}, now, ""); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaleCustomer is what the sale-screen picker may show: a name and the last
// three digits of the phone. Never email, address or notes.
type SaleCustomer struct {
	ID, Name, PhoneTail string
}

// MinSaleSearchRunes and MaxSaleSearchRows bound the picker so a cashier
// cannot list the whole customer base.
const (
	MinSaleSearchRunes = 2
	MaxSaleSearchRows  = 25
)

// SearchCustomersForSale finds customers by name (accent- and case-folded) or
// phone digits. A query shorter than MinSaleSearchRunes returns nothing.
func (r *POSRepo) SearchCustomersForSale(ctx context.Context, q string) ([]SaleCustomer, error) {
	q = strings.TrimSpace(q)
	if utf8.RuneCountInString(q) < MinSaleSearchRunes {
		return nil, nil
	}
	if rs := []rune(q); len(rs) > 100 {
		q = string(rs[:100])
	}
	clause := `instr(` + searchFoldSQLFunc + `(c.name), ?) > 0`
	args := []any{SearchFold(q)}
	if digits := phonenumber.Digits(q); len(digits) >= 4 {
		clause += ` OR instr(COALESCE(c.phone_e164,''), ?) > 0`
		args = append(args, digits)
		if k := phonenumber.TrailingKey(q); k != "" && k != digits {
			clause += ` OR instr(COALESCE(c.phone_e164,''), ?) > 0`
			args = append(args, k)
		}
	}
	args = append(args, MaxSaleSearchRows)
	rows, err := r.db.QueryContext(ctx, `SELECT c.id, c.name, COALESCE(c.phone,'') FROM customers c WHERE c.name <> '' AND (`+clause+`) ORDER BY c.name COLLATE NOCASE, c.id LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("search customers for sale: %w", err)
	}
	defer rows.Close()
	var out []SaleCustomer
	for rows.Next() {
		var c SaleCustomer
		var phone string
		if err := rows.Scan(&c.ID, &c.Name, &phone); err != nil {
			return nil, err
		}
		c.PhoneTail = phoneTail(phone)
		out = append(out, c)
	}
	return out, rows.Err()
}

// CustomerName returns a live customer's name ("" when missing or erased).
func (r *POSRepo) CustomerName(ctx context.Context, id string) (string, error) {
	var name string
	err := r.db.QueryRowContext(ctx, `SELECT name FROM customers WHERE id = ? AND name <> ''`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// SaleCustomerReceiptLines is what a receipt prints for the customer a sale
// was made for: the name, and the delivery address lines the sale used (the
// current one when none was recorded) when the customer holds one. name is ""
// when no customer is attached or the customer was erased. Nothing here is
// logged.
func (r *POSRepo) SaleCustomerReceiptLines(ctx context.Context, saleID string) (name string, lines []string, err error) {
	cid, name, err := r.SaleCustomer(ctx, saleID)
	if err != nil || cid == "" || name == "" {
		return "", nil, err
	}
	var row CustomerAddressRow
	var found bool
	var aid sql.NullString
	_ = r.db.QueryRowContext(ctx, `SELECT address_id FROM sale_customer_address WHERE sale_id = ?`, saleID).Scan(&aid)
	if aid.Valid && aid.String != "" {
		if rw, rerr := scanAddressRow(r.db.QueryRowContext(ctx, `SELECT `+addressCols+` FROM customer_address WHERE id = ?`, aid.String)); rerr == nil {
			row, found = rw, true
		}
	}
	if !found {
		row, found, _ = currentAddress(ctx, r.db, cid, "address")
	}
	if found && !row.Address.IsZero() {
		if row.Address.Company != "" {
			lines = append(lines, row.Address.Company)
		}
		if t := row.Address.Text(true); t != "" {
			lines = append(lines, strings.Split(t, "\n")...)
		}
	}
	return name, lines, nil
}

// SaleCustomer is the customer a sale was made for ("" and "" when none, or
// the customer was erased). The name never reaches a log.
func (r *POSRepo) SaleCustomer(ctx context.Context, saleID string) (id, name string, err error) {
	var cid, cname sql.NullString
	err = r.db.QueryRowContext(ctx, `SELECT s.customer_id, c.name FROM sales s LEFT JOIN customers c ON c.id = s.customer_id WHERE s.id = ?`, saleID).Scan(&cid, &cname)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return cid.String, cname.String, nil
}
