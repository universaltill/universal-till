package data

import (
	"context"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
)

// by_staff rolls the day's lines up by the staff each line carries (ADR-0249),
// refund lines subtract, untagged lines and other tills' lines stay out, and
// it needs no by_cashier switch.
func TestSalesAggregateForTill_ByStaff(t *testing.T) {
	f := seedSalesAggregateFixture(t)
	repo := NewPOSRepo(f.d.DB)
	for _, q := range []string{
		`UPDATE sale_lines SET staff_id = 'st-alex', staff_name = 'Alex' WHERE sale_id IN ('s1', 's3')`,
		`UPDATE sale_lines SET staff_id = 'st-sam', staff_name = 'Sam' WHERE sale_id IN ('s2', 'r1')`,
		`UPDATE sale_lines SET staff_id = 'st-alex', staff_name = 'Alex' WHERE sale_id = 's4'`, // another till
	} {
		mustExec(t, f.d, q)
	}

	agg, err := repo.SalesAggregateForTill(context.Background(), f.day, "reg-A", "self-till", false)
	if err != nil {
		t.Fatal(err)
	}
	want := []SalesAggregateStaff{
		{StaffID: "st-alex", Name: "Alex", Net: money.FromMinor(1190 + 1071), Qty: 3, Lines: 2},
		{StaffID: "st-sam", Name: "Sam", Net: money.FromMinor(0), Qty: 0, Lines: 1, Refunded: money.FromMinor(535)},
	}
	if !reflect.DeepEqual(agg.Staff, want) {
		t.Fatalf("staff = %+v\nwant %+v", agg.Staff, want)
	}

	// Nobody tagged: an empty list, never nil-sensitive for the encoder.
	mustExec(t, f.d, `UPDATE sale_lines SET staff_id = '', staff_name = ''`)
	agg, err = repo.SalesAggregateForTill(context.Background(), f.day, "reg-A", "self-till", false)
	if err != nil || len(agg.Staff) != 0 {
		t.Fatalf("untagged day: staff = %+v, err %v; want none", agg.Staff, err)
	}
}
