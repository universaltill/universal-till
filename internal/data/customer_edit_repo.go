package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Add / edit a customer from the Customers page (ut-docs#8120, slice 1).
// All SQL for the form lives here (guard-data-access). Customer values never
// reach an error text or an audit payload: only field names do.

// CustomerInput is the form's content, trimmed by the caller.
type CustomerInput struct {
	Name, Email, Phone, Address, Postcode string
	MarketingConsent                      bool
}

func (in CustomerInput) fields() CustomerFields {
	return CustomerFields{Name: in.Name, Email: in.Email, Phone: in.Phone, Address: in.Address, Postcode: in.Postcode}
}

// CustomerFieldsError names the fields that broke the rules (never a value).
type CustomerFieldsError struct{ Fields []string }

func (e *CustomerFieldsError) Error() string {
	return "customer fields invalid: " + strings.Join(e.Fields, ", ")
}

// CustomerDuplicate is a live customer a new or edited one may duplicate.
type CustomerDuplicate struct{ ID, Name string }

// CreateCustomer validates and inserts a customer in one transaction with its
// audit row, and returns the new id. Consent is recorded as now only when
// ticked; the row is not sample data.
func (r *POSRepo) CreateCustomer(ctx context.Context, actorID string, in CustomerInput, now time.Time) (string, error) {
	if bad := InvalidCustomerFields(in.fields()); len(bad) > 0 {
		return "", &CustomerFieldsError{Fields: bad}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	region, err := (&CustomerImportRepo{}).Region(ctx, tx)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	var consent any
	if in.MarketingConsent {
		consent = now.UTC().Format(time.RFC3339)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO customers (id, name, phone, phone_e164, email, address, postcode, marketing_consent_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, in.Name, nullIfEmpty(in.Phone), phoneE164Value(in.Phone, region), nullIfEmpty(in.Email),
		nullIfEmpty(in.Address), nullIfEmpty(in.Postcode), consent); err != nil {
		return "", fmt.Errorf("create customer: %w", err)
	}
	set := []string{"name"}
	f := in.fields()
	for _, n := range CustomerImportFieldNames[1:] {
		if f.Get(n) != "" {
			set = append(set, n)
		}
	}
	if in.MarketingConsent {
		set = append(set, "marketing_consent")
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_created", map[string]any{"fields": set}, now.UTC().Format(time.RFC3339), ""); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

// UpdateCustomer changes the form's fields of one live customer and returns
// the names of the fields that changed. No change writes nothing (nil, nil).
// Notes, loyalty number and the sample-data flag are never touched. A
// missing id or an erased shell is ErrCustomerNotFound.
func (r *POSRepo) UpdateCustomer(ctx context.Context, actorID, id string, in CustomerInput, now time.Time) ([]string, error) {
	if bad := InvalidCustomerFields(in.fields()); len(bad) > 0 {
		return nil, &CustomerFieldsError{Fields: bad}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	cur, ok, err := (&CustomerImportRepo{}).Get(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrCustomerNotFound
	}
	var storedConsent string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(marketing_consent_at,'') FROM customers WHERE id = ?`, id).Scan(&storedConsent); err != nil {
		return nil, fmt.Errorf("update customer: %w", err)
	}
	region, err := (&CustomerImportRepo{}).Region(ctx, tx)
	if err != nil {
		return nil, err
	}
	want := in.fields()
	var changed, cols []string
	var args []any
	for _, n := range CustomerImportFieldNames {
		if cur.Get(n) == want.Get(n) {
			continue
		}
		changed = append(changed, n)
		if n == "name" {
			cols = append(cols, "name = ?")
			args = append(args, want.Name)
			continue
		}
		cols = append(cols, n+" = ?")
		args = append(args, nullIfEmpty(want.Get(n)))
		if n == "phone" {
			cols = append(cols, "phone_e164 = ?")
			args = append(args, phoneE164Value(want.Phone, region))
		}
	}
	switch {
	case in.MarketingConsent && storedConsent == "":
		changed = append(changed, "marketing_consent")
		cols = append(cols, "marketing_consent_at = ?")
		args = append(args, now.UTC().Format(time.RFC3339))
	case !in.MarketingConsent && storedConsent != "":
		changed = append(changed, "marketing_consent")
		cols = append(cols, "marketing_consent_at = NULL")
	}
	if len(changed) == 0 {
		return nil, nil
	}
	args = append(args, id)
	if _, err := tx.ExecContext(ctx, `UPDATE customers SET `+strings.Join(cols, ", ")+` WHERE id = ? AND name <> ''`, args...); err != nil {
		return nil, fmt.Errorf("update customer: %w", err)
	}
	if err := r.InsertAudit(ctx, tx, actorID, "customer", id, "customer_updated", map[string]any{"fields": changed}, now.UTC().Format(time.RFC3339), ""); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return changed, nil
}

// FindCustomerDuplicates applies the import's match order (email, phone,
// name + postcode) and returns up to 3 other live customers. Blank fields
// never match; excludeID (the customer being edited) never counts. On an edit
// (excludeID set) only a field whose folded value differs from the stored row
// is matched: a match on an unchanged value is not news to the user (8120 B1).
func (r *POSRepo) FindCustomerDuplicates(ctx context.Context, in CustomerInput, excludeID string) ([]CustomerDuplicate, error) {
	imp := &CustomerImportRepo{}
	var ids []string
	seen := map[string]bool{excludeID: true}
	add := func(found []string) {
		for _, id := range found {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	region, err := imp.Region(ctx, r.db)
	if err != nil {
		return nil, err
	}
	emailChanged, phoneChanged, nameChanged, postcodeChanged := true, true, true, true
	if excludeID != "" {
		cur, ok, err := imp.Get(ctx, r.db, excludeID)
		if err != nil {
			return nil, err
		}
		if ok {
			emailChanged = FoldEmail(in.Email) != FoldEmail(cur.Email)
			phoneChanged = PhoneKey(in.Phone, region) != PhoneKey(cur.Phone, region)
			nameChanged = FoldText(in.Name) != FoldText(cur.Name)
			postcodeChanged = FoldPostcode(in.Postcode) != FoldPostcode(cur.Postcode)
		}
	}
	var found []string
	if emailChanged {
		if found, err = imp.FindByEmail(ctx, r.db, in.Email); err != nil {
			return nil, err
		}
		add(found)
	}
	if in.Phone != "" && phoneChanged {
		pending, err := imp.PendingPhoneIndex(ctx, r.db, region)
		if err != nil {
			return nil, err
		}
		if found, err = imp.FindByPhone(ctx, r.db, PhoneKey(in.Phone, region), pending); err != nil {
			return nil, err
		}
		add(found)
	}
	if nameChanged || postcodeChanged {
		if found, err = imp.FindByNamePostcode(ctx, r.db, in.Name, in.Postcode); err != nil {
			return nil, err
		}
		add(found)
	}
	if len(ids) > 3 {
		ids = ids[:3]
	}
	out := make([]CustomerDuplicate, 0, len(ids))
	for _, id := range ids {
		var name string
		err := r.db.QueryRowContext(ctx, `SELECT name FROM customers WHERE id = ? AND name <> ''`, id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("customer duplicates: %w", err)
		}
		out = append(out, CustomerDuplicate{ID: id, Name: name})
	}
	return out, nil
}
