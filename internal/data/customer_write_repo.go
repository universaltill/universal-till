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

// CustomerInput is the editable part of a customer.
type CustomerInput struct {
	Name, Phone, Email, Address, Postcode string
	MarketingConsent                      bool
	// Invoice / business info and delivery info (slice 3). Plain customer
	// data: a VAT number is public business information, not a secret.
	Company, VATNumber, BillingAddress                   string
	DeliveryAddress, DeliveryPhone, DeliveryInstructions string
	// The standard address shape (owner 2026-12-12). When a block is filled it
	// is the truth and Clean derives the old free-text fields (Address,
	// Postcode, BillingAddress, DeliveryAddress, Company) from it; a caller that
	// only sets the old fields (an importer) keeps working.
	Main, Billing CustomerAddress
	// BillingSame: the billing address is the Address (only the company, VAT
	// number and contact are billing's own). MainMoved / BillingMoved: the
	// customer moved, so the old row is closed and a new one opened (otherwise
	// an edit corrects the current row in place).
	BillingSame, MainMoved, BillingMoved bool
	BillingContact                       string
	Notes                                string // the customer's free-text notes (staff only)
}

const (
	maxCustomerName     = 200
	maxCustomerPhone    = 40
	maxCustomerEmail    = 254
	maxCustomerAddress  = 500
	maxCustomerPostcode = 16
	maxCustomerCompany  = 200
	maxCustomerVAT      = 20
	maxCustomerDelivery = 1000 // delivery instructions
	// Customer sources.
	CustomerSourceManual     = "manual"
	CustomerSourceSaleScreen = "sale_screen"
)

// Clean trims and validates the input; the first bad field is returned.
func (in CustomerInput) Clean() (CustomerInput, error) {
	out := CustomerInput{MarketingConsent: in.MarketingConsent, BillingSame: in.BillingSame, MainMoved: in.MainMoved, BillingMoved: in.BillingMoved}
	name, err := CheckSingleLineName(strings.TrimSpace(in.Name))
	if err != nil || name == "" || utf8.RuneCountInString(name) > maxCustomerName {
		return out, &CustomerFieldError{"name"}
	}
	out.Name = name
	phone := strings.TrimSpace(in.Phone)
	if phone != "" {
		if !utf8.ValidString(phone) || utf8.RuneCountInString(phone) > maxCustomerPhone || phonenumber.Digits(phone) == "" || strings.Trim(phone, "0123456789+()-. ") != "" {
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
	// Standard address blocks: validate, then derive the old free-text columns.
	for _, b := range []struct {
		in, out *CustomerAddress
		field   string
	}{{&in.Main, &out.Main, "address"}, {&in.Billing, &out.Billing, "billing_address"}} {
		c, ok := b.in.clean()
		if !ok {
			f := b.field
			if f == "address" && (len(strings.TrimSpace(b.in.Postcode)) > maxAddressPostcode || strings.ContainsAny(b.in.Postcode, "\r\n")) {
				f = "postcode"
			}
			return out, &CustomerFieldError{f}
		}
		*b.out = c
	}
	if out.BillingSame {
		out.Billing = CustomerAddress{Company: out.Billing.Company}
	}
	if !out.Main.IsZero() {
		in.Address, in.Postcode = out.Main.Text(false), out.Main.Postcode
		in.DeliveryAddress = out.Main.Text(true) // the Address is where it is delivered
	}
	if out.BillingSame {
		in.BillingAddress = out.Main.Text(true)
	} else if !out.Billing.IsZero() {
		in.BillingAddress = out.Billing.Text(true)
	}
	if !out.Billing.IsZero() {
		in.Company = out.Billing.Company
	}
	bc := strings.TrimSpace(in.BillingContact)
	if !utf8.ValidString(bc) || utf8.RuneCountInString(bc) > maxCustomerCompany || strings.ContainsAny(bc, "\r\n") {
		return out, &CustomerFieldError{"billing_contact"}
	}
	out.BillingContact = bc
	notes := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(in.Notes, "\r\n", "\n"), "\r", ""))
	if !utf8.ValidString(notes) || utf8.RuneCountInString(notes) > MaxCustomerNotesRunes {
		return out, &CustomerFieldError{"notes"}
	}
	out.Notes = notes
	addr := strings.TrimSpace(strings.ReplaceAll(in.Address, "\r\n", "\n"))
	if !utf8.ValidString(addr) || utf8.RuneCountInString(addr) > maxCustomerAddress {
		return out, &CustomerFieldError{"address"}
	}
	out.Address = addr
	pc := strings.TrimSpace(in.Postcode)
	if !utf8.ValidString(pc) || utf8.RuneCountInString(pc) > maxCustomerPostcode || strings.ContainsAny(pc, "\r\n") {
		return out, &CustomerFieldError{"postcode"}
	}
	out.Postcode = pc
	company := strings.TrimSpace(in.Company)
	if !utf8.ValidString(company) || utf8.RuneCountInString(company) > maxCustomerCompany || strings.ContainsAny(company, "\r\n") {
		return out, &CustomerFieldError{"company"}
	}
	out.Company = company
	// VAT number: letters, digits and the usual separators, kept as typed
	// except that spaces/dots/dashes are not required (stored upper case).
	vat := strings.ToUpper(strings.TrimSpace(in.VATNumber))
	if !utf8.ValidString(vat) || utf8.RuneCountInString(vat) > maxCustomerVAT || strings.Trim(vat, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 .-/") != "" {
		return out, &CustomerFieldError{"vat_number"}
	}
	out.VATNumber = vat
	var ferr *CustomerFieldError
	multi := func(v, field string, max int) string {
		v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
		if !utf8.ValidString(v) || utf8.RuneCountInString(v) > max {
			ferr = &CustomerFieldError{field}
		}
		return v
	}
	out.BillingAddress = multi(in.BillingAddress, "billing_address", maxCustomerAddress)
	if ferr != nil {
		return out, ferr
	}
	out.DeliveryAddress = multi(in.DeliveryAddress, "delivery_address", maxCustomerAddress)
	if ferr != nil {
		return out, ferr
	}
	dphone := strings.TrimSpace(in.DeliveryPhone)
	if dphone != "" && (!utf8.ValidString(dphone) || utf8.RuneCountInString(dphone) > maxCustomerPhone || phonenumber.Digits(dphone) == "" || strings.Trim(dphone, "0123456789+()-. ") != "") {
		return out, &CustomerFieldError{"delivery_phone"}
	}
	out.DeliveryPhone = dphone
	out.DeliveryInstructions = multi(in.DeliveryInstructions, "delivery_instructions", maxCustomerDelivery)
	if ferr != nil {
		return out, ferr
	}
	// An old caller (importer) that gave only the free-text fields: its text is
	// read as the standard address.
	if out.Main.IsZero() && out.Address != "" {
		out.Main = fromLegacyText(out.Address, out.Postcode)
	}
	if out.Billing.IsZero() && (out.BillingAddress != "" || out.Company != "") {
		out.Billing = fromLegacyText(out.BillingAddress, "")
		out.Billing.Company = out.Company
	}
	return out, nil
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

// CreateCustomer inserts a customer typed by hand and returns its id. The
// audit row names the fields that were filled, never their values.
func (r *POSRepo) CreateCustomer(ctx context.Context, in CustomerInput, actorID, source string) (string, error) {
	in, err := in.Clean()
	if err != nil {
		return "", err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	imp := &CustomerImportRepo{}
	region, err := imp.Region(ctx, tx)
	if err != nil {
		return "", err
	}
	id, err := imp.Create(ctx, tx, CustomerFields{Name: in.Name, Email: in.Email, Phone: in.Phone, Address: in.Address, Postcode: in.Postcode}, region)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano) // nanoseconds: updated_at is the edit-conflict token
	consentAt := any(nil)
	if in.MarketingConsent {
		consentAt = now
	}
	if _, err := tx.ExecContext(ctx, `UPDATE customers SET marketing_consent = ?, marketing_consent_at = ?, updated_at = ?, source = ?, rev = 1, sync_state = 'local',
  company_name = ?, vat_number = ?, billing_address = ?, delivery_address = ?, delivery_phone = ?, delivery_instructions = ?, billing_contact = ?, billing_same = ?, notes = ? WHERE id = ?`,
		b2i(in.MarketingConsent), consentAt, now, source,
		nullIfEmpty(in.Company), nullIfEmpty(in.VATNumber), nullIfEmpty(in.BillingAddress), nullIfEmpty(in.DeliveryAddress), nullIfEmpty(in.DeliveryPhone), nullIfEmpty(in.DeliveryInstructions),
		nullIfEmpty(in.BillingContact), b2i(in.BillingSame), nullIfEmpty(in.Notes), id); err != nil {
		return "", fmt.Errorf("customer create: %w", err)
	}
	for _, a := range []struct {
		kind string
		v    CustomerAddress
	}{{AddressKindAddress, in.Main}, {AddressKindBilling, in.Billing}} {
		if _, err := applyCustomerAddress(ctx, tx, id, a.kind, a.v, false, now); err != nil {
			return "", fmt.Errorf("customer create address: %w", err)
		}
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_created", map[string]any{"fields": filledFields(in)}, now, ""); err != nil {
		return "", err
	}
	if in.MarketingConsent {
		if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_consent_changed", map[string]any{"marketing_consent": true}, now, ""); err != nil {
			return "", err
		}
	}
	return id, tx.Commit()
}

func filledFields(in CustomerInput) []string {
	var f []string
	for _, p := range []struct{ n, v string }{{"name", in.Name}, {"phone", in.Phone}, {"email", in.Email}, {"address", in.Address}, {"postcode", in.Postcode},
		{"company", in.Company}, {"vat_number", in.VATNumber}, {"billing_address", in.BillingAddress},
		{"delivery_address", in.DeliveryAddress}, {"delivery_phone", in.DeliveryPhone}, {"delivery_instructions", in.DeliveryInstructions}} {
		if p.v != "" {
			f = append(f, p.n)
		}
	}
	return f
}

// UpdateCustomer saves an edit. expectedUpdatedAt is the updated_at the form
// was opened with ("" for a legacy row that has none); a different stored
// value means someone else saved first and returns ErrCustomerChanged with
// nothing written.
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
	var email, phone, upd, vat, dph, dins, bcon, curNotes sql.NullString
	var consent, bsame int
	err = tx.QueryRowContext(ctx, `SELECT name, email, phone, marketing_consent, updated_at,
  vat_number, delivery_phone, delivery_instructions, billing_contact, billing_same, notes FROM customers WHERE id = ? AND name <> ''`, id).
		Scan(&cur.Name, &email, &phone, &consent, &upd, &vat, &dph, &dins, &bcon, &bsame, &curNotes)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCustomerNotFound
	}
	if err != nil {
		return fmt.Errorf("customer update: %w", err)
	}
	if upd.String != expectedUpdatedAt {
		return ErrCustomerChanged
	}
	curMain, curBill, err := loadCustomerAddresses(ctx, tx, id)
	if err != nil {
		return fmt.Errorf("customer update: %w", err)
	}
	imp := &CustomerImportRepo{}
	region, err := imp.Region(ctx, tx)
	if err != nil {
		return err
	}
	cur.Email, cur.Phone = email.String, phone.String
	if in.Main.IsZero() && in.Address != "" {
		in.Main = fromLegacyText(in.Address, in.Postcode)
	}
	noCo := func(a CustomerAddress) CustomerAddress { a.Company = ""; return a }
	noPC := func(a CustomerAddress) CustomerAddress { a.Postcode = ""; return a }
	var changed []string
	for _, p := range []struct {
		n    string
		same bool
	}{{"name", cur.Name == in.Name}, {"phone", cur.Phone == in.Phone}, {"email", cur.Email == in.Email},
		{"address", noPC(noCo(curMain)) == noPC(noCo(in.Main))}, {"postcode", curMain.Postcode == in.Main.Postcode},
		{"company", curBill.Company == in.Billing.Company}, {"vat_number", vat.String == in.VATNumber},
		{"billing_address", noCo(curBill) == noCo(in.Billing)},
		{"notes", curNotes.String == in.Notes}, {"billing_same", (bsame == 1) == in.BillingSame}, {"billing_contact", bcon.String == in.BillingContact}, {"delivery_phone", dph.String == in.DeliveryPhone}, {"delivery_instructions", dins.String == in.DeliveryInstructions}} {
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
UPDATE customers SET name = ?, phone = ?, phone_e164 = ?, email = ?, address = ?, postcode = ?,
  company_name = ?, vat_number = ?, billing_address = ?, delivery_address = ?, delivery_phone = ?, delivery_instructions = ?,
  billing_contact = ?, billing_same = ?, notes = ?,
  marketing_consent = ?, marketing_consent_at = ?, updated_at = ?, rev = rev + 1,
  sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END
WHERE id = ? AND name <> ''`,
		in.Name, nullIfEmpty(in.Phone), phoneE164Value(in.Phone, region), nullIfEmpty(in.Email), nullIfEmpty(in.Address), nullIfEmpty(in.Postcode),
		nullIfEmpty(in.Company), nullIfEmpty(in.VATNumber), nullIfEmpty(in.BillingAddress), nullIfEmpty(in.DeliveryAddress), nullIfEmpty(in.DeliveryPhone), nullIfEmpty(in.DeliveryInstructions),
		nullIfEmpty(in.BillingContact), b2i(in.BillingSame), nullIfEmpty(in.Notes),
		b2i(in.MarketingConsent), consentAt, now, id); err != nil {
		return fmt.Errorf("customer update: %w", err)
	}
	if _, err := applyCustomerAddress(ctx, tx, id, AddressKindAddress, in.Main, in.MainMoved, now); err != nil {
		return fmt.Errorf("customer update address: %w", err)
	}
	if _, err := applyCustomerAddress(ctx, tx, id, AddressKindBilling, in.Billing, in.BillingMoved, now); err != nil {
		return fmt.Errorf("customer update address: %w", err)
	}
	if in.MainMoved && noPC(noCo(curMain)) != noPC(noCo(in.Main)) || in.MainMoved && curMain.Postcode != in.Main.Postcode {
		changed = append(changed, "address_moved")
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
