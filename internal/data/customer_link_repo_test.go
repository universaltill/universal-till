package data

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Plugins that link a record to a customer (owner 2026-12-16, design
// temp/booking-customers-design-1217.md seams S1/S2 and the single
// match-or-create function): first names by id, and ResolveCustomer.

func TestCustomerFirstNames_FirstTokenOnlyAndUnknownIDsAbsent(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	ravi, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Ravi Shankar Kumar", Phone: "07700 900111", Email: "ravi@example.com"}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	long, err := repo.CreateCustomer(ctx, CustomerInput{Name: strings.Repeat("Ä", 60) + " Smith"}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo.CustomerFirstNames(ctx, []string{ravi, long, "no-such-id", ravi})
	if err != nil {
		t.Fatal(err)
	}
	if got[ravi] != "Ravi" {
		t.Fatalf("first name of %q = %q, want Ravi (first word only, never the surname)", ravi, got[ravi])
	}
	if n := len([]rune(got[long])); n != MaxCustomerFirstNameRunes {
		t.Fatalf("a 60-rune first word comes back as %d runes, want the %d-rune cap", n, MaxCustomerFirstNameRunes)
	}
	if _, ok := got["no-such-id"]; ok {
		t.Fatal("an unknown id must be absent (the caller shows it as erased), never a guessed name")
	}
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2 (duplicates folded, unknown absent)", len(got))
	}
}

func TestCustomerFirstNames_RefusesMoreThanTheCap(t *testing.T) {
	_, repo := cpOpen(t)
	ids := make([]string, MaxCustomerNameLookup+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("id-%d", i)
	}
	if _, err := repo.CustomerFirstNames(context.Background(), ids); err == nil {
		t.Fatalf("%d ids must be refused (cap %d)", len(ids), MaxCustomerNameLookup)
	}
	if got, err := repo.CustomerFirstNames(context.Background(), nil); err != nil || len(got) != 0 {
		t.Fatalf("no ids = %v, %v; want an empty answer", got, err)
	}
}

func TestResolveCustomer_CreatesWhenNoPhoneOrEmailMatches(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	res, err := repo.ResolveCustomer(ctx, CustomerInput{Name: "Ravi", Phone: "07700 900222", MarketingConsent: true}, CustomerSourceDesk, "u1", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveCreated || res.ID == "" {
		t.Fatalf("result = %+v, want created with an id", res)
	}
	var src string
	var consent int
	if err := d.QueryRow(`SELECT source, marketing_consent FROM customers WHERE id = ?`, res.ID).Scan(&src, &consent); err != nil {
		t.Fatal(err)
	}
	if src != CustomerSourceDesk || consent != 0 {
		t.Fatalf("source=%q consent=%d, want desk and offers consent NOT set (allowConsent=false)", src, consent)
	}
}

func TestResolveCustomer_ConsentOnlyWhenAllowed(t *testing.T) {
	d, repo := cpOpen(t)
	res, err := repo.ResolveCustomer(context.Background(), CustomerInput{Name: "Mia", Email: "mia@example.com", MarketingConsent: true}, CustomerSourceDesk, "m1", true)
	if err != nil || res.Status != ResolveCreated {
		t.Fatalf("%+v %v", res, err)
	}
	var consent int
	_ = d.QueryRow(`SELECT marketing_consent FROM customers WHERE id = ?`, res.ID).Scan(&consent)
	if consent != 1 {
		t.Fatal("a manager's ticked consent box must be stored")
	}
}

func TestResolveCustomer_OneMatchLinksAndWritesNothing(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	sam, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Sam Barber", Phone: "07700 900333"}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	var before string
	_ = d.QueryRow(`SELECT updated_at FROM customers WHERE id = ?`, sam).Scan(&before)
	res, err := repo.ResolveCustomer(ctx, CustomerInput{Name: "Samuel", Phone: "07700 900333", Email: "new@example.com"}, CustomerSourceDesk, "u2", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveLinked || res.ID != sam {
		t.Fatalf("result = %+v, want linked to %s (same phone)", res, sam)
	}
	var name, email, after string
	_ = d.QueryRow(`SELECT name, COALESCE(email,''), updated_at FROM customers WHERE id = ?`, sam).Scan(&name, &email, &after)
	if name != "Sam Barber" || email != "" || after != before {
		t.Fatalf("existing customer changed (name %q email %q): a match never writes", name, email)
	}
	var n int
	_ = d.QueryRow(`SELECT COUNT(*) FROM customers`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d customers, want 1 (no create on a match)", n)
	}
}

func TestResolveCustomer_TwoCandidatesNeedReview(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	a, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Alex A", Phone: "07700 900444"}, "u1", CustomerSourceManual)
	b, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Alex B", Email: "alexb@example.com"}, "u1", CustomerSourceManual)
	res, err := repo.ResolveCustomer(ctx, CustomerInput{Name: "Alex", Phone: "07700 900444", Email: "alexb@example.com"}, CustomerSourceDesk, "u2", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveNeedsReview || res.ID != "" || len(res.Candidates) != 2 {
		t.Fatalf("result = %+v, want needs_review, no id, both candidates (%s, %s)", res, a, b)
	}
	for _, c := range res.Candidates {
		if strings.Contains(c.PhoneTail, "900444") {
			t.Fatalf("candidate shows %q: only the last three digits may show", c.PhoneTail)
		}
	}
}

func TestResolveCustomer_NameAloneNeverMatches(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	old, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Tom"}, "u1", CustomerSourceManual)
	res, err := repo.ResolveCustomer(ctx, CustomerInput{Name: "Tom"}, CustomerSourceDesk, "u2", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != ResolveCreated || res.ID == old {
		t.Fatalf("result = %+v, want a new customer (a name alone is never a match)", res)
	}
}

func TestResolveCustomer_RefusesUnknownSourceAndBadInput(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	if _, err := repo.ResolveCustomer(ctx, CustomerInput{Name: "Zed"}, "plugin:evil", "u", false); err == nil {
		t.Fatal("an unknown source must be refused")
	}
	if _, err := repo.ResolveCustomer(ctx, CustomerInput{Name: "Zed", Phone: "call me"}, CustomerSourceDesk, "u", false); err == nil {
		t.Fatal("a bad phone must be refused")
	}
}

func TestCustomerPickInfo_NameAndTailOnly(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	id, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Ravi K", Phone: "07700 900555", Email: "r@example.com"}, "u1", CustomerSourceManual)
	c, ok, err := repo.CustomerPickInfo(ctx, id)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if c.ID != id || c.Name != "Ravi K" || c.PhoneTail != "…555" {
		t.Fatalf("pick info = %+v, want name and the phone's last three digits", c)
	}
	if _, ok, err := repo.CustomerPickInfo(ctx, "gone"); err != nil || ok {
		t.Fatalf("unknown id: ok=%v err=%v, want not found", ok, err)
	}
}

// A sale the plugin's visit put a customer on prints that customer like any
// sale with a customer, and never a note (owner decision D3, 2026-12-16).
func TestSaleCustomerReceiptLines_NameNeverNotes(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	id, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Ravi Kumar", Phone: "07700 900999"}, "system", CustomerSourceDesk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, id, "", "Allergic to nut oil", "Sam", "system"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO sales (id, receipt_no, display_no, status, sale_type, subtotal, total, customer_id, created_at, completed_at) VALUES ('s-r','R-1','D-1','completed','sale',1500,1500,?,datetime('now'),datetime('now'))`, id); err != nil {
		t.Fatal(err)
	}
	name, lines, err := repo.SaleCustomerReceiptLines(ctx, "s-r")
	if err != nil {
		t.Fatal(err)
	}
	if name != "Ravi Kumar" {
		t.Fatalf("receipt customer = %q, want the customer's name", name)
	}
	for _, l := range append(lines, name) {
		if strings.Contains(l, "nut oil") || strings.Contains(l, "900999") {
			t.Fatalf("receipt line %q leaks a note or the phone", l)
		}
	}
}
