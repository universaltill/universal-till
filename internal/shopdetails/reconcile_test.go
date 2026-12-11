package shopdetails

import (
	"testing"
	"time"
)

func TestReconcile(t *testing.T) {
	now := time.Now().UTC()
	till := map[string]string{"street": "", "postcode": "M1 1AE", "city": "Manchester", "phone": "0161"}
	cloud := CloudCopy{Values: map[string]string{"street": "High St", "postcode": "M1 1AE", "city": "Leeds", "phone": "", "email": "a@b.co"}, UpdatedAt: now}

	r := Reconcile(till, cloud, now.Add(-time.Hour))
	if r.Prefill["street"] != "High St" || r.Prefill["email"] != "a@b.co" || len(r.Prefill) != 2 {
		t.Fatalf("prefill = %v", r.Prefill)
	}
	if len(r.Conflicts) != 1 || r.Conflicts[0].Field != "city" || !r.Conflicts[0].CloudNewer || r.Conflicts[0].Till != "Manchester" || r.Conflicts[0].Cloud != "Leeds" {
		t.Fatalf("conflicts = %+v", r.Conflicts)
	}
	// An empty cloud value never clears the till's; equal values need nothing.
	if _, ok := r.Prefill["phone"]; ok {
		t.Fatal("cloud-empty phone must not touch the till")
	}
	// Till newer: the conflict says so; unknown till time: not "cloud newer".
	if r := Reconcile(till, cloud, now.Add(time.Hour)); r.Conflicts[0].CloudNewer {
		t.Fatal("till is newer")
	}
	if r := Reconcile(till, cloud, time.Time{}); r.Conflicts[0].CloudNewer {
		t.Fatal("unknown till time must not claim cloud newer")
	}
	// No copy: nothing to do.
	if r := Reconcile(till, ParseCloudCopy(""), now); len(r.Prefill) != 0 || len(r.Conflicts) != 0 {
		t.Fatal("empty copy must be a no-op")
	}
	if c := ParseCloudCopy(`{"values":{"city":"X"},"updated_at":"2026-01-02T03:04:05Z"}`); c.Values["city"] != "X" || c.UpdatedAt.IsZero() {
		t.Fatalf("parse: %+v", c)
	}
	if c := ParseCloudCopy("{nope"); c.Values != nil {
		t.Fatal("malformed must be empty")
	}
}
