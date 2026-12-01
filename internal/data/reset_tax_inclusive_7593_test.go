package data_test

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7593 (SALE-2) review: sales.tax_inclusive (migration 137) must
// round-trip through sales_archive for the same reason as display_no in
// reset_test.go: ResetTransactionHistory copies an EXPLICIT column list, so a
// missed column comes back as NULL and the restored sale silently falls back
// to the header inference. 0 (exclusive) is seeded on purpose: it is the
// value a dropped column (NULL -> nil) cannot fake.
func TestResetThenRestoreRoundTrip_SaleTaxInclusive(t *testing.T) {
	d, x, count := resetTestDB(t, "restore_sale_tax_inclusive.db")
	seedFullSale(t, x)
	x(`UPDATE sales SET tax_inclusive = 0 WHERE id = 's1'`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	var archived *int64
	if err := d.DB.QueryRow(`SELECT tax_inclusive FROM sales_archive WHERE id='s1' AND reset_batch_id=?`, batchID).Scan(&archived); err != nil {
		t.Fatalf("read archived tax_inclusive: %v", err)
	}
	if archived == nil || *archived != 0 {
		t.Fatalf("archived tax_inclusive = %v, want 0", archived)
	}

	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if c := count("sales"); c != 2 {
		t.Fatalf("sales after restore: %d rows, want 2", c)
	}
	detail, ok, err := repo.GetSaleDetail(ctx, "R1")
	if err != nil {
		t.Fatalf("GetSaleDetail after restore: %v", err)
	}
	if !ok || detail.TaxInclusive == nil || *detail.TaxInclusive {
		t.Fatalf("restored sale must keep tax_inclusive = 0 (false, not nil): ok=%v got %v", ok, detail.TaxInclusive)
	}
}
