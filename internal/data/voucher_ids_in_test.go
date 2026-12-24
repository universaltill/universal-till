package data

import (
	"slices"
	"testing"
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
