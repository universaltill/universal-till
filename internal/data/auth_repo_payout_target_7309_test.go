package data

import "testing"

// ut-docs#7309 (T22): who may act at a till, who may receive a payout.
func TestIsPayoutTargetAndIsActiveOperator_T22(t *testing.T) {
	rows := []struct {
		name         string
		u            UserRow
		wantOperator bool
		wantTarget   bool
	}{
		{"active cashier", UserRow{ID: "c1", Role: "cashier", IsActive: true}, true, true},
		{"inactive cashier", UserRow{ID: "c2", Role: "cashier"}, false, false},
		{"payee", UserRow{ID: "p1", Role: PayeeRole}, false, true},
		{"retired payee", UserRow{ID: "p2", Role: PayeeRole, Retired: true}, false, false},
		{"system", UserRow{ID: "system", Role: "admin", IsActive: true}, true, false},
		{"kiosk", UserRow{ID: "kiosk", Role: "cashier", IsActive: true}, true, false},
	}
	var wantWorkers []string
	var all []UserRow
	for _, r := range rows {
		if got := IsActiveOperator(r.u); got != r.wantOperator {
			t.Errorf("IsActiveOperator(%s) = %v, want %v", r.name, got, r.wantOperator)
		}
		if got := IsPayoutTarget(r.u); got != r.wantTarget {
			t.Errorf("IsPayoutTarget(%s) = %v, want %v", r.name, got, r.wantTarget)
		}
		all = append(all, r.u)
		if r.wantTarget {
			wantWorkers = append(wantWorkers, r.u.ID)
		}
	}
	got := PayoutWorkers(all)
	if len(got) != len(wantWorkers) {
		t.Fatalf("PayoutWorkers = %d rows, want %d", len(got), len(wantWorkers))
	}
	for i, u := range got {
		if u.ID != wantWorkers[i] {
			t.Errorf("PayoutWorkers[%d] = %s, want %s", i, u.ID, wantWorkers[i])
		}
	}
}
