package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#4206: a kiosk pay-at-counter order is a HELD SALE until the
// cashier tenders it, so its tracking token lives in the held payload
// (pos.BasketSnapshot.tracking_token) first and moves to sales.tracking_token
// once the order is paid.

func TestNewOrderTrackingToken_IsRandomHex(t *testing.T) {
	a, err := NewOrderTrackingToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewOrderTrackingToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 32 || a == b {
		t.Fatalf("want two distinct 32-char tokens, got %q %q", a, b)
	}
}

// The paid sale adopts the token its held order carried; a sale that
// already has a token is never overwritten, and a token another sale holds
// is refused (UNIQUE) as an error the caller can log.
func TestAdoptOrderTrackingToken(t *testing.T) {
	d := openOrderStatusDB(t, "tracking_token_adopt.db")
	seedOrderStatusSale(t, d, "sale-1", "R-0001")
	seedOrderStatusSale(t, d, "sale-2", "R-0002")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	adopted, err := repo.AdoptOrderTrackingToken(ctx, "R-0001", "0123456789abcdef0123456789abcdef")
	if err != nil || !adopted {
		t.Fatalf("adopt: adopted=%v err=%v", adopted, err)
	}
	if tok, err := repo.OrderTrackingToken(ctx, "R-0001"); err != nil || tok != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("token after adopt = %q, %v", tok, err)
	}

	// Guarded: an already-tokened sale keeps its token.
	adopted, err = repo.AdoptOrderTrackingToken(ctx, "R-0001", "ffffffffffffffffffffffffffffffff")
	if err != nil || adopted {
		t.Fatalf("re-adopt must be a no-op: adopted=%v err=%v", adopted, err)
	}
	if tok, _ := repo.EnsureOrderTrackingToken(ctx, "R-0001"); tok != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("existing token overwritten: %q", tok)
	}

	// Collision with another sale's token: error, nothing written.
	if _, err := repo.AdoptOrderTrackingToken(ctx, "R-0002", "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("adopting a token another sale holds must fail")
	}
	var n int
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM sales WHERE receipt_no='R-0002' AND tracking_token IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatal("a refused adopt must leave the sale untokened")
	}

	// Empty token / unknown receipt: no-op, no error.
	if adopted, err := repo.AdoptOrderTrackingToken(ctx, "R-0002", ""); err != nil || adopted {
		t.Fatalf("empty token: adopted=%v err=%v", adopted, err)
	}
	if adopted, err := repo.AdoptOrderTrackingToken(ctx, "R-9999", "abababababababababababababababab"); err != nil || adopted {
		t.Fatalf("unknown receipt: adopted=%v err=%v", adopted, err)
	}
}

// A held order whose payload carries a token is listed by its customer order
// number only; one without a token, with an unparseable payload, last written
// before the bound (a replica kiosk's mirror of an order the main till already
// claimed must not wait forever, ut-docs#4206 review) or whose token a sale
// already holds is not.
func TestListTrackedHeldOrders(t *testing.T) {
	d := openOrderStatusDB(t, "tracking_token_held.db")
	ctx := context.Background()
	held := NewHeldSalesRepo(d.DB)
	const tok = "0123456789abcdef0123456789abcdef"
	for _, h := range []HeldSale{
		{ID: "hold-1", Label: "C-7 · Takeaway", Payload: `{"lines":[],"total":0,"display_no":"C-7","tracking_token":"` + tok + `"}`},
		{ID: "hold-2", Label: "Table 4", Payload: `{"lines":[],"total":0}`},
		{ID: "hold-3", Label: "broken", Payload: `not json`},
	} {
		if err := held.Upsert(ctx, h); err != nil {
			t.Fatalf("seed %s: %v", h.ID, err)
		}
	}
	repo := NewPOSRepo(d.DB)
	list := func(notBefore time.Time) []LiveTrackedOrder {
		t.Helper()
		l, err := repo.ListTrackedHeldOrders(ctx, notBefore)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	hourAgo := time.Now().Add(-time.Hour)
	l := list(hourAgo)
	if len(l) != 1 || l[0].Token != tok || l[0].DisplayNo != "C-7" || l[0].ReceiptNo != "C-7" {
		t.Fatalf("list = %+v, want hold-1 as C-7", l)
	}
	if _, err := time.Parse(time.RFC3339, l[0].StatusUpdatedAt); err != nil {
		t.Fatalf("status time %q is not RFC3339", l[0].StatusUpdatedAt)
	}
	if l := list(time.Now().Add(time.Minute)); len(l) != 0 {
		t.Fatalf("stale held row listed: %+v", l)
	}
	seedOrderStatusSale(t, d, "sale-1", "R-0001")
	if _, err := repo.AdoptOrderTrackingToken(ctx, "R-0001", tok); err != nil {
		t.Fatal(err)
	}
	if l := list(hourAgo); len(l) != 0 {
		t.Fatalf("a paid order is still listed as waiting: %+v", l)
	}
}
