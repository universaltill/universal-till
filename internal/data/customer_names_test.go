package data

import (
	"slices"
	"testing"
)

// A bug report masks the shop's customer names (ut-docs#8773).
func TestCustomerNames(t *testing.T) {
	db := b8OpenDB(t, "customer-names.db").DB
	for _, q := range []string{
		`INSERT INTO customers(id,name) VALUES('c1','Robin Sample')`,
		`INSERT INTO customers(id,name) VALUES('c2','')`,
		`INSERT INTO customers(id,name) VALUES('c3','Alex Example')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := NewPOSRepo(db).CustomerNames(t.Context(), 10)
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"Alex Example", "Robin Sample"}) {
		t.Fatalf("%q %v", got, err)
	}
	if got, _ := NewPOSRepo(db).CustomerNames(t.Context(), 1); len(got) != 1 {
		t.Fatalf("limit: %q", got)
	}
}
