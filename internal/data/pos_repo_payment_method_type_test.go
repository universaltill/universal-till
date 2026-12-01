package data

import (
	"context"
	"testing"
)

// ut-docs#7093 (ux round 2, D5): the reader's tender gate reads a method's
// type whether or not it is active, so an inactive record-only card cannot
// slip through as "unknown".
func TestPOSRepo_PaymentMethodType(t *testing.T) {
	dbo := newBatch8DB(t, "pmtype.db")
	repo := NewPOSRepo(dbo.DB)
	ctx := context.Background()
	if typ, ok, err := repo.PaymentMethodType(ctx, "card"); err != nil || !ok || typ != "card" {
		t.Fatalf("card = %q %v %v, want card true nil", typ, ok, err)
	}
	if _, err := dbo.DB.Exec(`UPDATE payment_methods SET is_active = 0 WHERE id = 'card'`); err != nil {
		t.Fatal(err)
	}
	if typ, ok, err := repo.PaymentMethodType(ctx, "card"); err != nil || !ok || typ != "card" {
		t.Fatalf("inactive card = %q %v %v, want card true nil", typ, ok, err)
	}
	if typ, ok, err := repo.PaymentMethodType(ctx, "nope"); err != nil || ok || typ != "" {
		t.Fatalf("missing = %q %v %v, want \"\" false nil", typ, ok, err)
	}
}
