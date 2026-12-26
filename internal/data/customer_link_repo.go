package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Customers linked from other screens (owner 2026-12-16; design
// temp/booking-customers-design-1217.md, seams S1 and S2). A plugin record
// (an appointment, a reservation, a rental) may hold an opaque customer id;
// the customer's name and contact live only here. This file is generic: it
// knows nothing about what the record is.

// Customer sources a record linked from another screen may carry (stored in
// customers.source). desk: staff typed it on a till screen; my: staff typed it
// in the shop's web back office; online: a guest typed it (not used until that
// phase passes its legal gate, temp/booking-guest-to-customer-legal-1217.md).
const (
	CustomerSourceDesk   = "desk"
	CustomerSourceMy     = "my"
	CustomerSourceOnline = "online"
)

// MaxCustomerNameLookup caps one CustomerFirstNames call (the host function
// customers_names hands the same cap to plugins).
const MaxCustomerNameLookup = 200

// MaxCustomerFirstNameRunes is the longest first name handed out.
const MaxCustomerFirstNameRunes = 40

// FirstName is the first word of a customer's name, at most
// MaxCustomerFirstNameRunes runes: what a screen that only needs to greet or
// list a person shows (never the surname, phone, email or address).
func FirstName(name string) string {
	f := strings.FieldsFunc(strings.TrimSpace(name), unicode.IsSpace)
	if len(f) == 0 {
		return ""
	}
	r := []rune(f[0])
	if len(r) > MaxCustomerFirstNameRunes {
		r = r[:MaxCustomerFirstNameRunes]
	}
	return string(r)
}

// CustomerFirstNames maps each id that names a live customer to its first
// name. Unknown or erased ids are absent; duplicates are folded. More than
// MaxCustomerNameLookup ids is an error.
func (r *POSRepo) CustomerFirstNames(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) > MaxCustomerNameLookup {
		return nil, fmt.Errorf("customer first names: %d ids (max %d)", len(ids), MaxCustomerNameLookup)
	}
	seen := map[string]bool{}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		args = append(args, id)
	}
	if len(args) == 0 {
		return out, nil
	}
	q := `SELECT id, name FROM customers WHERE name <> '' AND id IN (?` + strings.Repeat(",?", len(args)-1) + `)`
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("customer first names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if f := FirstName(name); f != "" {
			out[id] = f
		}
	}
	return out, rows.Err()
}

// CustomerPickInfo is what a picker shows for a chosen customer: the name and
// the phone's last three digits (ok=false when the id names no live customer).
func (r *POSRepo) CustomerPickInfo(ctx context.Context, id string) (SaleCustomer, bool, error) {
	var name, phone string
	err := r.db.QueryRowContext(ctx, `SELECT name, COALESCE(phone,'') FROM customers WHERE id = ? AND name <> ''`, id).Scan(&name, &phone)
	if errors.Is(err, sql.ErrNoRows) {
		return SaleCustomer{}, false, nil
	}
	if err != nil {
		return SaleCustomer{}, false, err
	}
	return SaleCustomer{ID: id, Name: name, PhoneTail: phoneTail(phone)}, true, nil
}

// ResolveStatus is ResolveCustomer's outcome.
type ResolveStatus string

const (
	// ResolveLinked: exactly one live customer has the same phone or email;
	// nothing of it was changed.
	ResolveLinked ResolveStatus = "linked"
	// ResolveCreated: nobody matched; a new customer was created.
	ResolveCreated ResolveStatus = "created"
	// ResolveNeedsReview: two or more customers match (or phone and email
	// name different people); nothing was linked or created.
	ResolveNeedsReview ResolveStatus = "needs_review"
)

// ResolveResult is ResolveCustomer's answer. Candidates (name + phone tail
// only) are set for needs_review.
type ResolveResult struct {
	ID         string
	Status     ResolveStatus
	Candidates []DuplicateHit
}

// resolveSources are the sources ResolveCustomer accepts.
var resolveSources = map[string]bool{CustomerSourceDesk: true, CustomerSourceMy: true, CustomerSourceOnline: true}

// ResolveCustomer is the one match-or-create rule for a person typed on
// another screen (a booking made at the desk or in the back office now; an
// online guest in a later, legally gated phase): the till's duplicate rule
// (same folded email or same phone key; a name alone never matches) decides.
// One match links to it and never writes to it; none creates a customer with
// the given source; more than one is needs_review with nothing written.
// allowConsent: the caller may store the offers tick (a manager on a till
// screen); otherwise the new customer's consent stays unticked.
func (r *POSRepo) ResolveCustomer(ctx context.Context, in CustomerInput, source, actorID string, allowConsent bool) (ResolveResult, error) {
	if !resolveSources[source] {
		return ResolveResult{}, fmt.Errorf("resolve customer: unknown source %q", source)
	}
	in.Address = nil
	clean, err := in.Clean()
	if err != nil {
		return ResolveResult{}, err
	}
	if !allowConsent {
		clean.MarketingConsent = false
	}
	hits, err := r.FindCustomerDuplicates(ctx, clean, "")
	if err != nil {
		return ResolveResult{}, err
	}
	switch len(hits) {
	case 0:
		id, err := r.CreateCustomer(ctx, clean, actorID, source)
		if err != nil {
			return ResolveResult{}, err
		}
		return ResolveResult{ID: id, Status: ResolveCreated}, nil
	case 1:
		return ResolveResult{ID: hits[0].ID, Status: ResolveLinked}, nil
	}
	return ResolveResult{Status: ResolveNeedsReview, Candidates: hits}, nil
}

// CustomerContact is what tells who a customer is.
type CustomerContact struct{ Name, Phone, PhoneE164, Email string }

// CustomerContacts returns up to limit customers, for a bug report to mask in
// its log lines (ut-docs#8773).
func (r *POSRepo) CustomerContacts(ctx context.Context, limit int) ([]CustomerContact, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT COALESCE(name,''), COALESCE(phone,''), COALESCE(phone_e164,''), COALESCE(email,'') FROM customers LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("customer contacts: %w", err)
	}
	defer rows.Close()
	var out []CustomerContact
	for rows.Next() {
		var c CustomerContact
		if err := rows.Scan(&c.Name, &c.Phone, &c.PhoneE164, &c.Email); err != nil {
			return out, fmt.Errorf("customer contacts: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("customer contacts: %w", err)
	}
	return out, nil
}
