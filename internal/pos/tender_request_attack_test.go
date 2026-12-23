package pos

import (
	"sync"
	"testing"
)

// ut-docs#8076 Tester additions: cases the first table left open (found by
// mutation: dropping row 3's actor check, row 5's request match, or the
// "never evict a running record" rule passed every test).

// Row 3 where it matters: a tender refused before any provider (row 8) or a
// spent tombstone (row 4) is "none" only for the cashier who sent it.
func TestTenderOutcomeFor_OtherActorNeverNone_8076(t *testing.T) {
	s, _ := trService(t)
	_, _ = s.Scan("A")
	if !s.TryBeginTenderFor(reqA, "u1") {
		t.Fatal("claim")
	}
	s.EndTender() // refused before any leg
	if o, _ := s.TenderOutcomeFor(reqA, "u2"); o != OutcomeUnknown {
		t.Fatalf("refused tender asked by another actor = %q, want unknown", o)
	}
	if o, _ := s.TenderOutcomeFor(reqA, "u1"); o != OutcomeNone {
		t.Fatalf("own refused tender = %q, want none", o)
	}
	// a tombstone spent by u1, asked by u2
	if o, _ := s.TenderOutcomeFor(reqN(77), "u1"); o != OutcomeNone {
		t.Fatalf("unseen id = %q", o)
	}
	if o, _ := s.TenderOutcomeFor(reqN(77), "u2"); o != OutcomeUnknown {
		t.Fatalf("tombstone asked by another actor = %q, want unknown", o)
	}
}

// Row 5's request match: a commit that saved nothing must not be answered with
// the receipt of a LATER sale (one that carries another id, or none).
func TestTenderOutcomeFor_NeverAnotherRequestsReceipt_8076(t *testing.T) {
	for _, laterID := range []string{"", reqN(2)} {
		s, _ := trService(t)
		_, _ = s.Scan("A")
		s.TryBeginTenderFor(reqA, "u1")
		s.BeginTenderCommit(s.TenderAttemptID())
		s.EndTenderCommit()
		s.EndTender() // commit point reached, no sale recorded
		runSale(t, s, laterID, "u1")
		o, sale := s.TenderOutcomeFor(reqA, "u1")
		if o != OutcomeUnknown || sale.SaleID != "" {
			t.Fatalf("later id %q: outcome %q sale %q, want unknown and no receipt", laterID, o, sale.SaleID)
		}
	}
}

// The cap never evicts the running tender's record: if it did, its re-read
// would find an unseen id and answer "none" for a tender that is running.
func TestTenderReqPruning_NeverEvictsRunning_8076(t *testing.T) {
	s, _ := trService(t)
	_, _ = s.Scan("A")
	if !s.TryBeginTenderFor(reqA, "u1") {
		t.Fatal("claim")
	}
	s.mu.Lock()
	for i := 0; i < tenderReqCap+50; i++ {
		s.tenderReqs[reqN(10000+i)] = &tenderReq{actor: "u1", at: s.lastSaleClock().Add(1)} // ended, unanswered: evictable (a spent one never is, M2)
	}
	s.pruneTenderReqsLocked(s.lastSaleClock(), "")
	_, still := s.tenderReqs[reqA]
	n := len(s.tenderReqs)
	s.mu.Unlock()
	if !still {
		t.Fatal("the running tender's record was evicted")
	}
	if n > tenderReqCap {
		t.Fatalf("cap not enforced: %d", n)
	}
}

// Readers start BEFORE the claim: either a read spent the id (then the claim
// is refused and nothing runs), or the claim won and no read ever says none.
func TestTenderOutcomeFor_ReadersBeforeClaim_Race_8076(t *testing.T) {
	for i := 0; i < 300; i++ {
		s, _ := trService(t)
		_, _ = s.Scan("A")
		id := reqN(9000 + i)
		var wg sync.WaitGroup
		var mu sync.Mutex
		seen := map[TenderOutcome]int{}
		start := make(chan struct{})
		for g := 0; g < 3; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for k := 0; k < 20; k++ {
					o, _ := s.TenderOutcomeFor(id, "u1")
					mu.Lock()
					seen[o]++
					mu.Unlock()
				}
			}()
		}
		claimed := false
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if !s.TryBeginTenderFor(id, "u1") {
				return
			}
			claimed = true
			s.MarkTenderLegSent()
			s.BeginTenderCommit(s.TenderAttemptID())
			s.Reset()
			s.RecordCompletedSale(CompletedSale{SaleID: "s1", Actor: "u1"})
			s.EndTenderCommit()
			s.EndTender()
		}()
		close(start)
		wg.Wait()
		if claimed && seen[OutcomeNone] > 0 {
			t.Fatalf("iter %d: the tender ran AND a read said none: %v", i, seen)
		}
		if !claimed && seen[OutcomeRecovered] > 0 {
			t.Fatalf("iter %d: refused tender read recovered: %v", i, seen)
		}
	}
}
