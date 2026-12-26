package data

import (
	"testing"
)

// A bug report masks what tells who a customer is (ut-docs#8773).
func TestCustomerContacts(t *testing.T) {
	db := b8OpenDB(t, "customer-contacts.db").DB
	for _, q := range []string{
		`INSERT INTO customers(id,name,phone,email) VALUES('c1','Robin Sample','020 555 0142','robin@example.test')`,
		`INSERT INTO customers(id,name) VALUES('c2','')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := NewPOSRepo(db).CustomerContacts(t.Context(), 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	want := CustomerContact{Name: "Robin Sample", Phone: "020 555 0142", Email: "robin@example.test"}
	if got[0] != want && got[1] != want {
		t.Fatalf("%+v", got)
	}
	if got, _ := NewPOSRepo(db).CustomerContacts(t.Context(), 1); len(got) != 1 {
		t.Fatalf("limit: %+v", got)
	}
}
