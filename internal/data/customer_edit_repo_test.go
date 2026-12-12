package data

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// ut-docs#8120: create/update/duplicate lookup for the Customers page form.

func ceCustomer(t *testing.T, repo *POSRepo, in CustomerInput) string {
	t.Helper()
	id, err := repo.CreateCustomer(context.Background(), "u1", in, time.Now().UTC())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return id
}

func ceCol(t *testing.T, repo *POSRepo, id, col string) string {
	t.Helper()
	var v string
	if err := repo.db.QueryRow(`SELECT COALESCE(CAST(`+col+` AS TEXT),'<NULL>') FROM customers WHERE id = ?`, id).Scan(&v); err != nil {
		t.Fatalf("col %s: %v", col, err)
	}
	return v
}

func TestCreateCustomer_StoresTrimmedAndPhoneE164(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('store.country','GB')`)
	id := ceCustomer(t, repo, CustomerInput{Name: "Zoë", Phone: "07700 900123", Email: "Z@Example.com", Address: "1 High St", Postcode: "AB1 2CD"})
	if got := ceCol(t, repo, id, "phone_e164"); got != "+447700900123" {
		t.Fatalf("phone_e164 = %s", got)
	}
	if got := ceCol(t, repo, id, "is_sample_data"); got != "0" {
		t.Fatalf("is_sample_data = %s", got)
	}
	got, err := repo.LookupCustomersByPhone(context.Background(), "+44 7700 900123")
	if err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	// name only: contact columns stay NULL
	id2 := ceCustomer(t, repo, CustomerInput{Name: "Walk In"})
	if got := ceCol(t, repo, id2, "phone_e164"); got != "" {
		t.Errorf("phone_e164 = %q, want empty (as the import writes it)", got)
	}
	for _, c := range []string{"phone", "email", "address", "postcode", "marketing_consent_at"} {
		if got := ceCol(t, repo, id2, c); got != "<NULL>" {
			t.Errorf("%s = %q, want NULL", c, got)
		}
	}
}

func TestCreateCustomer_ConsentNullUnlessTicked(t *testing.T) {
	_, repo := cpOpen(t)
	a := ceCustomer(t, repo, CustomerInput{Name: "A"})
	b := ceCustomer(t, repo, CustomerInput{Name: "B", MarketingConsent: true})
	if got := ceCol(t, repo, a, "marketing_consent_at"); got != "<NULL>" {
		t.Fatalf("unticked = %s", got)
	}
	got := ceCol(t, repo, b, "marketing_consent_at")
	if _, err := time.Parse(time.RFC3339, got); err != nil {
		t.Fatalf("ticked = %q: %v", got, err)
	}
}

func TestUpdateCustomer_ConsentKeepsDateThenClears(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	id := ceCustomer(t, repo, CustomerInput{Name: "A"})
	t1 := time.Now().UTC().Add(-time.Hour)
	ch, err := repo.UpdateCustomer(ctx, "u1", id, CustomerInput{Name: "A", MarketingConsent: true}, t1)
	if err != nil || len(ch) != 1 || ch[0] != "marketing_consent" {
		t.Fatalf("tick: %v %v", ch, err)
	}
	first := ceCol(t, repo, id, "marketing_consent_at")
	if first != t1.Format(time.RFC3339) {
		t.Fatalf("consent date = %s", first)
	}
	ch, err = repo.UpdateCustomer(ctx, "u1", id, CustomerInput{Name: "A2", MarketingConsent: true}, time.Now().UTC())
	if err != nil || len(ch) != 1 || ch[0] != "name" {
		t.Fatalf("re-save: %v %v", ch, err)
	}
	if got := ceCol(t, repo, id, "marketing_consent_at"); got != first {
		t.Fatalf("date changed: %s -> %s", first, got)
	}
	ch, err = repo.UpdateCustomer(ctx, "u1", id, CustomerInput{Name: "A2"}, time.Now().UTC())
	if err != nil || len(ch) != 1 || ch[0] != "marketing_consent" {
		t.Fatalf("untick: %v %v", ch, err)
	}
	if got := ceCol(t, repo, id, "marketing_consent_at"); got != "<NULL>" {
		t.Fatalf("after untick = %s", got)
	}
}

func TestUpdateCustomer_DiffsAndAuditsFieldNamesOnly(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('store.country','GB')`)
	ctx := context.Background()
	id := ceCustomer(t, repo, CustomerInput{Name: "Pat", Phone: "07700 900123", Email: "pat@example.com"})
	mustExec(t, d, `UPDATE customers SET notes = 'keep me', loyalty_no = 'L1', is_sample_data = 1 WHERE id = ?`, id)
	ch, err := repo.UpdateCustomer(ctx, "u1", id, CustomerInput{Name: "Pat", Phone: "07911 123456", Email: "pat@example.com"}, time.Now().UTC())
	if err != nil || len(ch) != 1 || ch[0] != "phone" {
		t.Fatalf("changed = %v err %v", ch, err)
	}
	if got := ceCol(t, repo, id, "phone_e164"); got != "+447911123456" {
		t.Fatalf("e164 = %s", got)
	}
	if ceCol(t, repo, id, "notes") != "keep me" || ceCol(t, repo, id, "loyalty_no") != "L1" || ceCol(t, repo, id, "is_sample_data") != "1" {
		t.Fatal("notes/loyalty/sample flag must be untouched")
	}
	var payload, entity string
	if err := d.QueryRow(`SELECT data_json, entity_id FROM audit_log WHERE action='customer_updated'`).Scan(&payload, &entity); err != nil {
		t.Fatal(err)
	}
	if payload != `{"fields":["phone"]}` || entity != id {
		t.Fatalf("audit %q entity %q", payload, entity)
	}
	var leaks int
	_ = d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE data_json LIKE '%7911%' OR data_json LIKE '%pat@%'`).Scan(&leaks)
	if leaks != 0 {
		t.Fatal("value leaked into audit")
	}
	var created string
	if err := d.QueryRow(`SELECT data_json FROM audit_log WHERE action='customer_created'`).Scan(&created); err != nil || created != `{"fields":["name","email","phone"]}` {
		t.Fatalf("created audit %q %v", created, err)
	}
}

func TestUpdateCustomer_NoChangeWritesNoAudit(t *testing.T) {
	d, repo := cpOpen(t)
	id := ceCustomer(t, repo, CustomerInput{Name: "Pat", Email: "p@example.com"})
	ch, err := repo.UpdateCustomer(context.Background(), "u1", id, CustomerInput{Name: "Pat", Email: "p@example.com"}, time.Now().UTC())
	if err != nil || ch != nil {
		t.Fatalf("got %v %v", ch, err)
	}
	var n int
	_ = d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='customer_updated'`).Scan(&n)
	if n != 0 {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestUpdateCustomer_ErasedShellAndMissingNotFound(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('shell','')`)
	for _, id := range []string{"shell", "nope"} {
		if _, err := repo.UpdateCustomer(context.Background(), "u1", id, CustomerInput{Name: "X"}, time.Now().UTC()); !errors.Is(err, ErrCustomerNotFound) {
			t.Errorf("%s: err = %v", id, err)
		}
	}
}

func TestCreateCustomer_InvalidFieldsRefusedNothingWritten(t *testing.T) {
	d, repo := cpOpen(t)
	_, err := repo.CreateCustomer(context.Background(), "u1", CustomerInput{Name: "", Email: "secret-no-at"}, time.Now().UTC())
	var fe *CustomerFieldsError
	if !errors.As(err, &fe) || strings.Join(fe.Fields, ",") != "name,email" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("error carries a value")
	}
	var n, a int
	_ = d.QueryRow(`SELECT COUNT(*) FROM customers`).Scan(&n)
	_ = d.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='customer_created'`).Scan(&a)
	if n != 0 || a != 0 {
		t.Fatalf("customers %d audit %d", n, a)
	}
}

func TestFindCustomerDuplicates_EmailPhoneNamePostcodeAndExcludesSelf(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('store.country','GB')`)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO customers (id, name, email) VALUES ('e1','Em','pat@example.com')`)
	mustExec(t, d, `INSERT INTO customers (id, name, phone, phone_e164) VALUES ('p1','Ph','07700 900123','+447700900123')`)
	mustExec(t, d, `INSERT INTO customers (id, name, phone, phone_e164) VALUES ('p2','Pending','07911 123456',NULL)`)
	mustExec(t, d, `INSERT INTO customers (id, name, postcode) VALUES ('n1','Zoë  Smith','ab1 2cd')`)
	mustExec(t, d, `INSERT INTO customers (id, name, email) VALUES ('shell','','pat@example.com')`)
	ids := func(in CustomerInput, ex string) string {
		got, err := repo.FindCustomerDuplicates(ctx, in, ex)
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, g := range got {
			s = append(s, g.ID)
		}
		return strings.Join(s, ",")
	}
	if got := ids(CustomerInput{Name: "x", Email: "  PAT@Example.COM "}, ""); got != "e1" {
		t.Errorf("email: %q", got)
	}
	if got := ids(CustomerInput{Name: "x", Phone: "+44 7700 900123"}, ""); got != "p1" {
		t.Errorf("phone: %q", got)
	}
	if got := ids(CustomerInput{Name: "x", Phone: "07911123456"}, ""); got != "p2" {
		t.Errorf("pending phone: %q", got)
	}
	if got := ids(CustomerInput{Name: "zoë smith", Postcode: "AB12CD"}, ""); got != "n1" {
		t.Errorf("name+postcode: %q", got)
	}
	if got := ids(CustomerInput{Name: "Zoë Smith"}, ""); got != "" {
		t.Errorf("name only must not match: %q", got)
	}
	if got := ids(CustomerInput{Name: "x"}, ""); got != "" {
		t.Errorf("blank fields must not match: %q", got)
	}
	if got := ids(CustomerInput{Name: "x", Email: "pat@example.com"}, "e1"); got != "" {
		t.Errorf("self excluded: %q", got)
	}
	for i := 0; i < 5; i++ {
		mustExec(t, d, `INSERT INTO customers (id, name, email) VALUES (?, 'Many', 'many@example.com')`, "m"+string(rune('a'+i)))
	}
	if got := ids(CustomerInput{Name: "x", Email: "many@example.com"}, ""); len(strings.Split(got, ",")) != 3 {
		t.Errorf("cap 3: %q", got)
	}
}

// B1 (8120): on edit only a field whose value changed is matched against
// other customers; an unchanged shared email/phone/name+postcode never warns.
func TestFindCustomerDuplicates_EditMatchesOnlyChangedFields(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('store.country','GB')`)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO customers (id, name, email, phone, phone_e164, postcode) VALUES ('a','Ann Twin','twin@example.com','07700 900123','+447700900123','AB1 2CD')`)
	mustExec(t, d, `INSERT INTO customers (id, name, email, phone, phone_e164, postcode) VALUES ('b','Ann Twin','twin@example.com','07700 900123','+447700900123','AB1 2CD')`)
	ids := func(in CustomerInput, ex string) string {
		got, err := repo.FindCustomerDuplicates(ctx, in, ex)
		if err != nil {
			t.Fatal(err)
		}
		var s []string
		for _, g := range got {
			s = append(s, g.ID)
		}
		return strings.Join(s, ",")
	}
	same := CustomerInput{Name: "Ann Twin", Email: "TWIN@example.com ", Phone: "+44 7700 900123", Postcode: "ab12cd", Address: "new address", MarketingConsent: true}
	if got := ids(same, "b"); got != "" {
		t.Errorf("edit with nothing identifying changed warned: %q", got)
	}
	if got := ids(same, ""); got != "a,b" {
		t.Errorf("add still checks every field: %q", got)
	}
	in := same
	in.Email = "other@example.com"
	in.Phone = "07700 900123"
	if got := ids(in, "b"); got != "" {
		t.Errorf("changed email with no match: %q", got)
	}
	mustExec(t, d, `INSERT INTO customers (id, name, email) VALUES ('c','Cee','new@example.com')`)
	in.Email = "new@example.com"
	if got := ids(in, "b"); got != "c" {
		t.Errorf("changed email onto another customer: %q", got)
	}
	in = same
	in.Name = "Ann Twin Jr"
	mustExec(t, d, `INSERT INTO customers (id, name, postcode) VALUES ('j','Ann Twin Jr','AB1 2CD')`)
	if got := ids(in, "b"); got != "j" {
		t.Errorf("changed name onto name+postcode match: %q", got)
	}
}
