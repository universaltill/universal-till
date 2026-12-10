package pos

import (
	"testing"
	"time"
)

// ut-docs#6925: the cashier engine remembers its last completed sale's
// rendered view so a client that lost the tender response can re-show it.

func recordedService(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	s := newHoldService()
	now := time.Unix(1_700_000_000, 0) // relative clock origin, advanced by tests
	s.lastSaleNow = func() time.Time { return now }
	s.RecordCompletedSale(CompletedSale{SaleID: "s1", ReceiptNo: "R-1", Actor: "u1", ViewHTML: "<p>receipt</p>"})
	return s, &now
}

func TestRecoverCompletedSale_AfterRecordSameActor(t *testing.T) {
	s, _ := recordedService(t)
	for i := 0; i < 2; i++ { // not consumed
		got, ok := s.RecoverCompletedSale("u1")
		if !ok || got.SaleID != "s1" || got.ReceiptNo != "R-1" || got.ViewHTML != "<p>receipt</p>" {
			t.Fatalf("call %d: ok=%v got=%+v", i, ok, got)
		}
	}
}

func TestRecoverCompletedSale_NoneRecorded(t *testing.T) {
	if _, ok := newHoldService().RecoverCompletedSale("u1"); ok {
		t.Fatal("nothing recorded must not recover")
	}
}

func TestRecoverCompletedSale_InvalidAfterBasketEdit(t *testing.T) {
	cases := map[string]func(s *Service){
		"scan":     func(s *Service) { _, _ = s.Scan("A") },
		"discount": func(s *Service) { s.SetDiscountPercent(500) },
		"customer": func(s *Service) { s.SetCustomer("c1", "Jo") },
		"reset":    func(s *Service) { s.Reset() },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := recordedService(t)
			mutate(s)
			if _, ok := s.RecoverCompletedSale("u1"); ok {
				t.Fatalf("%s after the sale must invalidate the recovery", name)
			}
		})
	}
}

func TestRecoverCompletedSale_ClearedByTryBeginTender(t *testing.T) {
	s, _ := recordedService(t)
	if !s.TryBeginTender() {
		t.Fatal("claim refused")
	}
	s.EndTender()
	if _, ok := s.RecoverCompletedSale("u1"); ok {
		t.Fatal("a new tender claim must clear the marker")
	}
}

func TestRecoverCompletedSale_FalseWhileTenderInFlight(t *testing.T) {
	s, _ := recordedService(t)
	s.mu.Lock()
	s.tenderInFlight = true
	s.mu.Unlock()
	if _, ok := s.RecoverCompletedSale("u1"); ok {
		t.Fatal("must not recover while a tender runs")
	}
}

func TestRecoverCompletedSale_ExpiresAfterTTL(t *testing.T) {
	s, now := recordedService(t)
	*now = now.Add(LastSaleTTL - time.Minute)
	if _, ok := s.RecoverCompletedSale("u1"); !ok {
		t.Fatal("inside the TTL must recover")
	}
	*now = now.Add(time.Minute + time.Second)
	if _, ok := s.RecoverCompletedSale("u1"); ok {
		t.Fatal("past the TTL must not recover")
	}
}

func TestRecoverCompletedSale_OtherActorRefusedButKept(t *testing.T) {
	s, _ := recordedService(t)
	if _, ok := s.RecoverCompletedSale("u2"); ok {
		t.Fatal("another cashier must not see the receipt")
	}
	if _, ok := s.RecoverCompletedSale("u1"); !ok {
		t.Fatal("the right cashier must still recover it")
	}
}
