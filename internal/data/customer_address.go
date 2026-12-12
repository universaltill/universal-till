package data

import (
	"context"
	"database/sql"
	"strings"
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

// customerAddressColumns lists a block's columns in struct order (company,
// line1..line4, city, region, country) and the postcode column.
func customerAddressColumns(prefix, postcodeCol string) []string {
	cols := []string{prefix + "_company", prefix + "_line1", prefix + "_line2", prefix + "_line3", prefix + "_line4"}
	if postcodeCol != "" {
		cols = append(cols, postcodeCol)
	}
	return append(cols, prefix+"_city", prefix+"_region", prefix+"_country")
}

func (a CustomerAddress) args(withPostcode bool) []any {
	out := []any{nullIfEmpty(a.Company), nullIfEmpty(a.Line1), nullIfEmpty(a.Line2), nullIfEmpty(a.Line3), nullIfEmpty(a.Line4)}
	if withPostcode {
		out = append(out, nullIfEmpty(a.Postcode))
	}
	return append(out, nullIfEmpty(a.City), nullIfEmpty(a.Region), nullIfEmpty(a.Country))
}

// customerAddressSet is "col = ?, col = ?" for the three blocks, and their args.
func customerAddressSet(main, billing, delivery CustomerAddress) (string, []any) {
	var sets []string
	var args []any
	for _, b := range []struct {
		prefix, pc string
		a          CustomerAddress
	}{{"address", "", main}, {"billing", "billing_postcode", billing}, {"delivery", "delivery_postcode", delivery}} {
		for _, c := range customerAddressColumns(b.prefix, b.pc) {
			sets = append(sets, c+" = ?")
		}
		args = append(args, b.a.args(b.pc != "")...)
	}
	return strings.Join(sets, ", "), args
}

type addressQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// loadCustomerAddresses reads the three blocks. A block whose standard columns
// are all empty but whose old free text is set is built from that text, so a
// customer saved before migration 152 (or by an importer) still shows its
// address.
func loadCustomerAddresses(ctx context.Context, q addressQuerier, id string) (main, billing, delivery CustomerAddress, err error) {
	var legacyAddr, legacyPC, legacyBill, legacyDel, legacyCo string
	dests := []any{&legacyAddr, &legacyPC, &legacyBill, &legacyDel, &legacyCo}
	var mainNull, billNull, delNull [9]sql.NullString
	for i := range mainNull {
		dests = append(dests, &mainNull[i])
	}
	for i := range billNull {
		dests = append(dests, &billNull[i])
	}
	for i := range delNull {
		dests = append(dests, &delNull[i])
	}
	query := `SELECT COALESCE(address,''), COALESCE(postcode,''), COALESCE(billing_address,''), COALESCE(delivery_address,''), COALESCE(company_name,'')`
	// main block: company, line1..4, postcode(existing), city, region, country
	order := []string{"address_company", "address_line1", "address_line2", "address_line3", "address_line4", "postcode", "address_city", "address_region", "address_country"}
	order = append(order, customerAddressColumns("billing", "billing_postcode")...)
	order = append(order, customerAddressColumns("delivery", "delivery_postcode")...)
	for _, c := range order {
		query += ", " + c
	}
	query += ` FROM customers WHERE id = ?`
	if err = q.QueryRowContext(ctx, query, id).Scan(dests...); err != nil {
		return main, billing, delivery, err
	}
	get := func(n [9]sql.NullString) CustomerAddress {
		return CustomerAddress{Company: n[0].String, Line1: n[1].String, Line2: n[2].String, Line3: n[3].String, Line4: n[4].String,
			Postcode: n[5].String, City: n[6].String, Region: n[7].String, Country: n[8].String}
	}
	main, billing, delivery = get(mainNull), get(billNull), get(delNull)
	if main.Line1 == "" && main.Line2 == "" && main.City == "" && legacyAddr != "" {
		main = fromLegacyText(legacyAddr, main.Postcode)
	}
	if main.Postcode == "" {
		main.Postcode = legacyPC
	}
	if billing.Line1 == "" && billing.Line2 == "" && billing.City == "" && legacyBill != "" {
		c := billing.Company
		billing = fromLegacyText(legacyBill, billing.Postcode)
		billing.Company = c
	}
	if billing.Company == "" {
		billing.Company = legacyCo
	}
	if delivery.Line1 == "" && delivery.Line2 == "" && delivery.City == "" && legacyDel != "" {
		c := delivery.Company
		delivery = fromLegacyText(legacyDel, delivery.Postcode)
		delivery.Company = c
	}
	return main, billing, delivery, nil
}
