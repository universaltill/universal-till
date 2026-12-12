package data

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ut-docs#8120 slice 1: add, edit and remove a customer by hand.

func TestCreateCustomer_StoresAllFieldsUntickedConsentAndAuditsFieldNamesOnly(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	id, err := repo.CreateCustomer(ctx, CustomerInput{Name: "  Sam Barber ", Phone: "07700 900123", Email: "sam@example.com", Postcode: "M1 1AA"}, "system", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.GetCustomerDetail(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Sam Barber" || c.Phone != "07700 900123" || c.Email != "sam@example.com" || c.Postcode != "M1 1AA" || c.MarketingConsent || c.UpdatedAt == "" {
		t.Fatalf("customer = %+v, want trimmed name, the typed fields, consent unticked and an updated_at", c)
	}
	var src, state string
	var rev int
	var e164 string
	if err := d.QueryRow(`SELECT source, sync_state, rev, COALESCE(phone_e164,'') FROM customers WHERE id = ?`, id).Scan(&src, &state, &rev, &e164); err != nil {
		t.Fatal(err)
	}
	if src != "manual" || state != "local" || rev != 1 || e164 == "" {
		t.Fatalf("source=%q sync_state=%q rev=%d phone_e164=%q, want manual/local/1 and a normalised phone", src, state, rev, e164)
	}
	var payload string
	if err := d.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE entity_id = ? AND action = 'customer_created'`, id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, "name") || strings.Contains(payload, "sam@example.com") || strings.Contains(payload, "Sam") || strings.Contains(payload, "900123") {
		t.Fatalf("audit payload = %q, want field names and no value", payload)
	}
}

func TestCustomerInput_Clean_RefusesBadFields(t *testing.T) {
	for name, tc := range map[string]struct {
		in    CustomerInput
		field string
	}{
		"empty name":      {CustomerInput{Name: "  "}, "name"},
		"line break name": {CustomerInput{Name: "A\nB"}, "name"},
		"long name":       {CustomerInput{Name: strings.Repeat("a", 201)}, "name"},
		"letters phone":   {CustomerInput{Name: "A", Phone: "call me"}, "phone"},
		"no digit phone":  {CustomerInput{Name: "A", Phone: "+-"}, "phone"},
		"email no dot":    {CustomerInput{Name: "A", Email: "a@b"}, "email"},
		"email spaces":    {CustomerInput{Name: "A", Email: "a b@c.com"}, "email"},
		"long postcode":   {CustomerInput{Name: "A", Postcode: strings.Repeat("1", 17)}, "postcode"},
		"long address":    {CustomerInput{Name: "A", Address: strings.Repeat("x", 501)}, "address"},
	} {
		_, err := tc.in.Clean()
		var fe *CustomerFieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: err = %v, want a refusal of %q", name, err, tc.field)
		}
	}
	if _, err := (CustomerInput{Name: "سارا"}).Clean(); err != nil {
		t.Errorf("an RTL name must be accepted: %v", err)
	}
}

func TestFindCustomerDuplicates_ByEmailAndPhoneNeverByNameAlone(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES (?, 'GB')`, StoreCountrySettingsKey)
	ctx := context.Background()
	a, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Pat", Phone: "07700 900123", Email: "Pat@Example.com"}, "system", CustomerSourceManual)
	if _, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Sam"}, "system", CustomerSourceManual); err != nil {
		t.Fatal(err)
	}
	hits, _ := repo.FindCustomerDuplicates(ctx, CustomerInput{Name: "Other", Email: " pat@example.com "}, "")
	if len(hits) != 1 || hits[0].ID != a || hits[0].PhoneTail != "…123" {
		t.Fatalf("email hits = %+v, want Pat with phone tail …123", hits)
	}
	if hits, _ = repo.FindCustomerDuplicates(ctx, CustomerInput{Name: "Other", Phone: "+44 7700 900123"}, ""); len(hits) != 1 || hits[0].ID != a {
		t.Fatalf("phone hits = %+v, want Pat", hits)
	}
	if hits, _ = repo.FindCustomerDuplicates(ctx, CustomerInput{Name: "Pat"}, ""); len(hits) != 0 {
		t.Fatalf("a name alone is never a duplicate, got %+v", hits)
	}
	if hits, _ = repo.FindCustomerDuplicates(ctx, CustomerInput{Name: "Pat", Email: "pat@example.com"}, a); len(hits) != 0 {
		t.Fatalf("the customer being edited is excluded, got %+v", hits)
	}
}

func TestUpdateCustomer_ChangesFieldsConflictsAndConsentDate(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	id, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Pat", Phone: "07700 900123"}, "system", CustomerSourceManual)
	c, _ := repo.GetCustomerDetail(ctx, id)
	if err := repo.UpdateCustomer(ctx, id, CustomerInput{Name: "Pat", Phone: "07700 900999", Email: "p@example.com", MarketingConsent: true}, c.UpdatedAt, "system"); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.GetCustomerDetail(ctx, id)
	if got.Phone != "07700 900999" || got.Email != "p@example.com" || !got.MarketingConsent || got.MarketingConsentAt == "" {
		t.Fatalf("after edit = %+v", got)
	}
	var rev int
	var e164 string
	_ = d.QueryRow(`SELECT rev, phone_e164 FROM customers WHERE id = ?`, id).Scan(&rev, &e164)
	if rev != 2 || !strings.HasSuffix(e164, "900999") {
		t.Fatalf("rev=%d phone_e164=%q, want rev 2 and the new number", rev, e164)
	}
	// A second form opened before that save is refused, nothing written.
	if err := repo.UpdateCustomer(ctx, id, CustomerInput{Name: "Changed"}, c.UpdatedAt, "system"); !errors.Is(err, ErrCustomerChanged) {
		t.Fatalf("stale save err = %v, want ErrCustomerChanged", err)
	}
	if after, _ := repo.GetCustomerDetail(ctx, id); after.Name != "Pat" {
		t.Fatalf("stale save wrote %q", after.Name)
	}
	var consentAudits int
	_ = d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND action = 'customer_consent_changed'`, id).Scan(&consentAudits)
	if consentAudits != 1 {
		t.Fatalf("consent audits = %d, want 1", consentAudits)
	}
	if err := repo.UpdateCustomer(ctx, "nope", CustomerInput{Name: "X"}, "", "system"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("missing customer err = %v", err)
	}
}

func TestCustomerRemove_ErasePathDeletesTheRow(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	id, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Pat", Email: "pat@example.com"}, "system", CustomerSourceManual)
	ok, err := repo.EraseCustomer(ctx, id, "system", "")
	if err != nil || !ok {
		t.Fatalf("erase = %v, %v", ok, err)
	}
	if _, err := repo.GetCustomerDetail(ctx, id); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("after erase err = %v, want not found", err)
	}
}

func TestSearchCustomersForSale_NameFoldedPhoneTailNoMoreThanNeededAndMinTwoChars(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES (?, 'GB')`, StoreCountrySettingsKey)
	_, _ = repo.CreateCustomer(ctx, CustomerInput{Name: "Zoë Barber", Phone: "07700 900123", Email: "zoe@example.com", Address: "1 High St"}, "system", CustomerSourceManual)
	_, _ = repo.CreateCustomer(ctx, CustomerInput{Name: "100%_Fan"}, "system", CustomerSourceManual)
	got, err := repo.SearchCustomersForSale(ctx, "zoë")
	if err != nil || len(got) != 1 || got[0].Name != "Zoë Barber" || got[0].PhoneTail != "…123" {
		t.Fatalf("name search = %+v, %v; want Zoë Barber with tail …123", got, err)
	}
	if got, _ = repo.SearchCustomersForSale(ctx, "z"); len(got) != 0 {
		t.Fatalf("a 1-character query must return nothing, got %+v", got)
	}
	if got, _ = repo.SearchCustomersForSale(ctx, ""); len(got) != 0 {
		t.Fatalf("an empty query must return nothing, got %+v", got)
	}
	if got, _ = repo.SearchCustomersForSale(ctx, "900123"); len(got) != 1 {
		t.Fatalf("phone search = %+v, want Zoë", got)
	}
	if got, _ = repo.SearchCustomersForSale(ctx, "_%"); len(got) != 0 {
		t.Fatalf("%% and _ are not wildcards, got %+v", got)
	}
	if got, _ = repo.SearchCustomersForSale(ctx, "100%"); len(got) != 1 || got[0].Name != "100%_Fan" {
		t.Fatalf("literal percent = %+v", got)
	}
}
