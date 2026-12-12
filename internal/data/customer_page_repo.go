package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/phonenumber"
)

// Customers page (ut-docs#7946): the repository side of /customers — a
// paged, searchable list, one customer's detail, their visit history across
// live and archived sales, and the staff notes. All SQL for the page lives
// here (guard-data-access).

var (
	// ErrCustomerNotFound: no such customer, or an erased shell (name '').
	ErrCustomerNotFound = errors.New("customer not found")
	// ErrCustomerNotesInvalid: notes that are not valid UTF-8.
	ErrCustomerNotesInvalid = errors.New("customer notes: invalid UTF-8")
	// ErrCustomerNotesTooLong: notes longer than MaxCustomerNotesRunes.
	ErrCustomerNotesTooLong = errors.New("customer notes too long")
)

const (
	// MaxCustomerNotesRunes bounds a customer's notes.
	MaxCustomerNotesRunes = 2000
	// CustomerPageSize is the list's page size.
	CustomerPageSize = 50
	// CustomerVisitsLimit is how many visits the detail page shows.
	CustomerVisitsLimit = 100
)

// CustomerListFilter selects one page of the list. Limit is clamped to
// 1..100 (default CustomerPageSize), Offset to 0..1_000_000.
type CustomerListFilter struct {
	Query         string
	Limit, Offset int
}

// CustomerListRow is one list row. LastVisit is a stored timestamp, "" when
// the customer has no completed sale.
type CustomerListRow struct {
	ID, Name, Phone, LastVisit string
}

// ListCustomersPage lists customers by name. The search matches the name
// (case-folded via SearchFold, which keeps accents) or the phone (literal text, or digits against
// phone_e164). Erased shells (name ”) are never listed.
func (r *POSRepo) ListCustomersPage(ctx context.Context, f CustomerListFilter) ([]CustomerListRow, error) {
	if f.Limit <= 0 {
		f.Limit = CustomerPageSize
	}
	if f.Limit > 100 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if f.Offset > 1_000_000 {
		f.Offset = 1_000_000
	}
	q := `
SELECT c.id, c.name, COALESCE(c.phone,''),
  MAX(COALESCE((SELECT MAX(COALESCE(s.completed_at, s.created_at)) FROM sales s
                WHERE s.customer_id = c.id AND s.status = 'completed' AND s.sale_type = 'sale'), ''),
      COALESCE((SELECT MAX(COALESCE(a.completed_at, a.created_at)) FROM sales_archive a
                WHERE a.customer_id = c.id AND a.status = 'completed' AND a.sale_type = 'sale'), ''))
FROM customers c
WHERE c.name <> ''`
	var args []any
	if term := strings.TrimSpace(f.Query); term != "" {
		clause := ` AND (instr(` + searchFoldSQLFunc + `(c.name), ?) > 0 OR c.phone LIKE ? ESCAPE '\'`
		args = append(args, SearchFold(term), "%"+likeLiteral.Replace(term)+"%")
		if digits := phonenumber.Digits(term); len(digits) >= 4 {
			clause += ` OR instr(COALESCE(c.phone_e164,''), ?) > 0`
			args = append(args, digits)
			if k := phonenumber.TrailingKey(term); k != "" && k != digits {
				clause += ` OR instr(COALESCE(c.phone_e164,''), ?) > 0`
				args = append(args, k)
			}
		}
		q += clause + `)`
	}
	q += `
ORDER BY c.name COLLATE NOCASE, c.id
LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list customers page: %w", err)
	}
	defer rows.Close()
	var out []CustomerListRow
	for rows.Next() {
		var c CustomerListRow
		if err := rows.Scan(&c.ID, &c.Name, &c.Phone, &c.LastVisit); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CustomerDetail is the detail page's customer row.
type CustomerDetail struct {
	ID, Name, Phone, Email, Address, Postcode, Notes, CreatedAt string
	// MarketingConsent is the shop's record that the customer agreed to be
	// contacted about offers (never implied; ut-docs#8120). UpdatedAt is the
	// edit-conflict token the edit form carries.
	MarketingConsent   bool
	MarketingConsentAt string
	UpdatedAt          string
	// Invoice / business info and delivery info (ut-docs#8120 slice 3).
	Company, VATNumber, BillingAddress                   string
	DeliveryAddress, DeliveryPhone, DeliveryInstructions string
	// The standard address blocks (owner 2026-12-12); built from the old free
	// text when only that is stored.
	Main, Billing  CustomerAddress
	BillingSame    bool
	BillingContact string
}

// HasBusiness / HasDelivery say whether the detail page shows those cards.
func (c CustomerDetail) HasBusiness() bool {
	return c.Company != "" || c.VATNumber != "" || c.BillingAddress != "" || !c.Billing.IsZero() || c.BillingContact != "" || c.BillingSame
}
func (c CustomerDetail) HasDelivery() bool {
	return c.DeliveryAddress != "" || c.DeliveryPhone != "" || c.DeliveryInstructions != ""
}

// GetCustomerDetail returns one customer; ErrCustomerNotFound for a missing
// row or an erased shell.
func (r *POSRepo) GetCustomerDetail(ctx context.Context, id string) (CustomerDetail, error) {
	var c CustomerDetail
	err := r.db.QueryRowContext(ctx, `
SELECT id, name, COALESCE(phone,''), COALESCE(email,''), COALESCE(address,''),
       COALESCE(postcode,''), COALESCE(notes,''), COALESCE(created_at,''),
       marketing_consent, COALESCE(marketing_consent_at,''), COALESCE(updated_at,''),
       COALESCE(company_name,''), COALESCE(vat_number,''), COALESCE(billing_address,''),
       COALESCE(delivery_address,''), COALESCE(delivery_phone,''), COALESCE(delivery_instructions,''), COALESCE(billing_contact,''), billing_same
FROM customers WHERE id = ? AND name <> ''`, id).
		Scan(&c.ID, &c.Name, &c.Phone, &c.Email, &c.Address, &c.Postcode, &c.Notes, &c.CreatedAt, &c.MarketingConsent, &c.MarketingConsentAt, &c.UpdatedAt,
			&c.Company, &c.VATNumber, &c.BillingAddress, &c.DeliveryAddress, &c.DeliveryPhone, &c.DeliveryInstructions, &c.BillingContact, &c.BillingSame)
	if errors.Is(err, sql.ErrNoRows) {
		return CustomerDetail{}, ErrCustomerNotFound
	}
	if err != nil {
		return CustomerDetail{}, fmt.Errorf("get customer detail: %w", err)
	}
	if c.Main, c.Billing, err = loadCustomerAddresses(ctx, r.db, id); err != nil {
		return CustomerDetail{}, fmt.Errorf("get customer detail: %w", err)
	}
	return c, nil
}

// CustomerVisitLine is one line of a visit.
type CustomerVisitLine struct {
	Name      string
	Quantity  float64
	StaffName string
}

// CustomerVisit is one sale (or return) linked to the customer.
type CustomerVisit struct {
	SaleID, ReceiptNo, DisplayNo, Status, SaleType, At string // At = COALESCE(completed_at, created_at)
	Total                                              money.Money
	Archived                                           bool
	Lines                                              []CustomerVisitLine
}

// CustomerVisits returns the customer's newest visits (completed or voided
// sales and returns, live and archived; a return is the customer's when its
// original sale is), with their lines. more reports
// that older visits exist beyond limit. It never reads the LAN sales mirror.
func (r *POSRepo) CustomerVisits(ctx context.Context, customerID string, limit int) ([]CustomerVisit, bool, error) {
	if limit <= 0 {
		limit = CustomerVisitsLimit
	}
	// A return made through the refund page carries no customer_id (the
	// refund SaleInput has none); it is the customer's through its sale_links
	// row to an original sale that is. Both link tables and both sale tables
	// are read, so a reset that archived only part of the chain still shows it.
	const ownReturn = `(customer_id = ? OR (sale_type = 'return' AND id IN (
  SELECT k.sale_id FROM sale_links k WHERE k.original_sale_id IN (SELECT id FROM sales WHERE customer_id = ? UNION SELECT id FROM sales_archive WHERE customer_id = ?)
  UNION
  SELECT k.sale_id FROM sale_links_archive k WHERE k.original_sale_id IN (SELECT id FROM sales WHERE customer_id = ? UNION SELECT id FROM sales_archive WHERE customer_id = ?))))`
	rows, err := r.db.QueryContext(ctx, `
SELECT id, receipt_no, COALESCE(display_no,''), status, sale_type, total,
       COALESCE(completed_at, created_at) AS at, 0 AS archived
  FROM sales WHERE `+ownReturn+` AND status IN ('completed','voided') AND sale_type IN ('sale','return')
UNION ALL
SELECT id, receipt_no, COALESCE(display_no,''), status, sale_type, total,
       COALESCE(completed_at, created_at), 1
  FROM sales_archive WHERE `+ownReturn+` AND status IN ('completed','voided') AND sale_type IN ('sale','return')
ORDER BY at DESC, id DESC LIMIT ?`,
		customerID, customerID, customerID, customerID, customerID,
		customerID, customerID, customerID, customerID, customerID, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("customer visits: %w", err)
	}
	defer rows.Close()
	var visits []CustomerVisit
	for rows.Next() {
		var v CustomerVisit
		var total int64
		var archived int
		if err := rows.Scan(&v.SaleID, &v.ReceiptNo, &v.DisplayNo, &v.Status, &v.SaleType, &total, &v.At, &archived); err != nil {
			return nil, false, err
		}
		v.Total, v.Archived = money.FromMinor(total), archived == 1
		visits = append(visits, v)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(visits) > limit
	if more {
		visits = visits[:limit]
	}
	if len(visits) == 0 {
		return visits, more, nil
	}
	ids := make([]any, 0, len(visits)*2)
	marks := make([]string, len(visits))
	idx := make(map[string]int, len(visits))
	for i, v := range visits {
		marks[i] = "?"
		ids = append(ids, v.SaleID)
		idx[v.SaleID] = i
	}
	in := strings.Join(marks, ",")
	args := append(append([]any{}, ids...), ids...)
	lrows, err := r.db.QueryContext(ctx, `
SELECT sale_id, line_no, name_snapshot, quantity, COALESCE(staff_name,'') FROM sale_lines WHERE sale_id IN (`+in+`)
UNION ALL
SELECT sale_id, line_no, name_snapshot, quantity, COALESCE(staff_name,'') FROM sale_lines_archive WHERE sale_id IN (`+in+`)
ORDER BY 1, 2`, args...)
	if err != nil {
		return nil, false, fmt.Errorf("customer visit lines: %w", err)
	}
	defer lrows.Close()
	for lrows.Next() {
		var saleID string
		var no int
		var l CustomerVisitLine
		if err := lrows.Scan(&saleID, &no, &l.Name, &l.Quantity, &l.StaffName); err != nil {
			return nil, false, err
		}
		if i, ok := idx[saleID]; ok {
			visits[i].Lines = append(visits[i].Lines, l)
		}
	}
	return visits, more, lrows.Err()
}

// UpdateCustomerNotes stores a customer's notes: trimmed, carriage returns
// dropped, "" stored as NULL. Over MaxCustomerNotesRunes or invalid UTF-8 is
// refused with the row unchanged; a missing customer is ErrCustomerNotFound.
// The migration-023 trigger bumps sync_admin_version, so replicas follow.
func (r *POSRepo) UpdateCustomerNotes(ctx context.Context, id, notes string) error {
	if !utf8.ValidString(notes) {
		return ErrCustomerNotesInvalid
	}
	notes = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(notes, "\r\n", "\n"), "\r", ""))
	if utf8.RuneCountInString(notes) > MaxCustomerNotesRunes {
		return ErrCustomerNotesTooLong
	}
	res, err := r.db.ExecContext(ctx, `UPDATE customers SET notes = ?, updated_at = ?, rev = rev + 1, sync_state = CASE WHEN sync_state = 'sent' THEN 'pending' ELSE sync_state END WHERE id = ? AND name <> ''`, nullIfEmpty(notes), time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("update customer notes: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrCustomerNotFound
	}
	return nil
}
