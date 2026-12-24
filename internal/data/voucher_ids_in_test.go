package data

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVoucherIDsIn(t *testing.T) {
	ctx, repo := t.Context(), NewPOSRepo(b8OpenDB(t, "voucher-ids-in.db").DB)
	for _, id := range []string{"GS-2026-004711", "GS-2026-009999", "Fest %_ 12"} {
		vSeedVoucher(t, ctx, repo, id, 1000)
	}
	got, err := repo.VoucherIDsIn(ctx, "a gs-2026-004711 b Fest %_ 12 c")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if want := []string{"Fest %_ 12", "GS-2026-004711"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got, err := repo.VoucherIDsIn(ctx, ""); err != nil || len(got) != 0 {
		t.Fatalf("empty text: %q, %v", got, err)
	}
}

// 20,000 vouchers and a report full of panic stacks took over the 2 seconds
// the report gives it (ut-docs#8773 review), so the report carried them all.
func TestVoucherIDsIn_ManyVouchersAndLongLines(t *testing.T) {
	ctx, db := t.Context(), b8OpenDB(t, "voucher-ids-many.db").DB
	repo := NewPOSRepo(db)
	vSeedVoucher(t, ctx, repo, "GS-2026-000000", 1000)
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 20000)
INSERT INTO vouchers(id, original_amount, balance, currency, voucher_type, purpose, status, created_at)
SELECT printf('GS-2026-%06d', i), 1000, 1000, 'EUR', voucher_type, purpose, status, '2024-01-01T00:00:00Z' FROM n, (SELECT voucher_type, purpose, status FROM vouchers LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	var stack strings.Builder
	for i := range 6000 {
		fmt.Fprintf(&stack, "goroutine %d [running]: internal/pages.(*mux).ServeHTTP(0x%x, 2026)\n", i, i*4099)
	}
	text := stack.String() + "code GS-2026-019999 refused"
	start := time.Now()
	got, err := repo.VoucherIDsIn(ctx, text)
	if err != nil || !slices.Equal(got, []string{"GS-2026-019999"}) {
		t.Fatalf("got %q, %v", got, err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("took %s", took)
	}
}

// Out of time half way: the numbers found so far still get masked.
func TestVoucherIDsIn_KeepsWhatItFoundWhenTimeRunsOut(t *testing.T) {
	ctx, repo := t.Context(), NewPOSRepo(b8OpenDB(t, "voucher-ids-cut.db").DB)
	for i := range 50 {
		vSeedVoucher(t, ctx, repo, fmt.Sprintf("GS-%04d", i), 1000)
	}
	var text strings.Builder
	for i := range 50 {
		fmt.Fprintf(&text, "GS-%04d ", i)
	}
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	seen := 0
	voucherIDScanned = func() {
		if seen++; seen == 10 {
			cancel()
		}
	}
	t.Cleanup(func() { voucherIDScanned = func() {} })
	got, err := repo.VoucherIDsIn(cut, text.String())
	if err == nil {
		t.Fatal("the cut-off was not reported")
	}
	if len(got) < 10 || len(got) == 50 {
		t.Fatalf("kept %d numbers, want those read before the cut-off", len(got))
	}
}
