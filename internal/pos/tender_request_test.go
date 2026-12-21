package pos

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// ut-docs#8076 / ADR-0277: the till answers a lost-tender re-read from the
// request id the client sent. `none` is only ever said together with spending
// the id; anything ambiguous is `unknown`.

const reqA = "0123456789abcdef0123456789abcdef"

func reqN(n int) string { return fmt.Sprintf("%032x", n) }

func trService(t *testing.T) (*Service, *time.Time) {
	t.Helper()
	s := newHoldService()
	now := time.Unix(1_700_000_000, 0)
	s.lastSaleNow = func() time.Time { return now }
	return s, &now
}

// runSale drives the engine the way the tender handler does for one saved sale.
func runSale(t *testing.T, s *Service, id, actor string) {
	t.Helper()
	if !s.TryBeginTenderFor(id, actor) {
		t.Fatalf("claim refused for %s", id)
	}
	s.MarkTenderLegSent()
	if !s.BeginTenderCommit(s.TenderAttemptID()) {
		t.Fatal("commit refused")
	}
	s.Reset() // the handler records AFTER the sale's own reset (post-reset gen)
	s.RecordCompletedSale(CompletedSale{SaleID: "s1", ReceiptNo: "R-1", Actor: actor, ViewHTML: "<p>r</p>"})
	s.EndTenderCommit()
	s.EndTender()
}

func TestTenderOutcomeFor_Table_8076(t *testing.T) {
	scan := func(s *Service) { _, _ = s.Scan("A") }
	cases := []struct {
		name  string
		setup func(s *Service, now *time.Time)
		actor string
		want  TenderOutcome
	}{
		{"1 any tender in flight", func(s *Service, _ *time.Time) {
			scan(s)
			s.TryBeginTenderFor(reqN(9), "u1") // another tab
		}, "u1", OutcomePending},
		{"2 unseen id, basket has lines", func(s *Service, _ *time.Time) { scan(s) }, "u1", OutcomeNone},
		{"2 unseen id, empty basket", func(s *Service, _ *time.Time) {}, "u1", OutcomeUnknown},
		{"3 other actor", func(s *Service, _ *time.Time) {
			scan(s)
			runSale(t, s, reqA, "u1")
		}, "u2", OutcomeUnknown},
		{"4 spent tombstone, lines", func(s *Service, _ *time.Time) {
			scan(s)
			s.TenderOutcomeFor(reqA, "u1") // spends it
		}, "u1", OutcomeNone},
		{"4 spent tombstone, basket emptied", func(s *Service, _ *time.Time) {
			scan(s)
			s.TenderOutcomeFor(reqA, "u1")
			s.Reset()
		}, "u1", OutcomeUnknown},
		{"5 recovered", func(s *Service, _ *time.Time) {
			scan(s)
			runSale(t, s, reqA, "u1")
		}, "u1", OutcomeRecovered},
		{"6 commit reached, TTL expired", func(s *Service, now *time.Time) {
			scan(s)
			runSale(t, s, reqA, "u1")
			*now = now.Add(LastSaleTTL + time.Second)
		}, "u1", OutcomeUnknown},
		{"6 commit reached, basket changed after", func(s *Service, _ *time.Time) {
			scan(s)
			runSale(t, s, reqA, "u1")
			_, _ = s.Scan("A")
		}, "u1", OutcomeUnknown},
		{"6 commit reached, no sale recorded", func(s *Service, _ *time.Time) {
			scan(s)
			s.TryBeginTenderFor(reqA, "u1")
			s.BeginTenderCommit(s.TenderAttemptID())
			s.EndTenderCommit()
			s.EndTender()
		}, "u1", OutcomeUnknown},
		{"7 card leg sent, no commit", func(s *Service, _ *time.Time) {
			scan(s)
			s.TryBeginTenderFor(reqA, "u1")
			s.MarkTenderLegSent()
			s.EndTender()
		}, "u1", OutcomeUnknown},
		{"8 refused before any provider", func(s *Service, _ *time.Time) {
			scan(s)
			s.TryBeginTenderFor(reqA, "u1")
			s.EndTender()
		}, "u1", OutcomeNone},
		{"8 refused while an earlier tender is locked", func(s *Service, _ *time.Time) {
			scan(s)
			s.LockTender("tapstripe:120;", PendingTender{})
			s.TryBeginTenderFor(reqA, "u1")
			s.EndTender()
		}, "u1", OutcomeUnknown},
		{"2 unseen id while an earlier tender is locked", func(s *Service, _ *time.Time) {
			scan(s)
			s.LockTender("tapstripe:120;", PendingTender{})
		}, "u1", OutcomeUnknown},
		{"4 spent tombstone, then an earlier tender locks", func(s *Service, _ *time.Time) {
			scan(s)
			s.TenderOutcomeFor(reqA, "u1")
			s.LockTender("tapstripe:120;", PendingTender{})
		}, "u1", OutcomeUnknown},
		{"8 refused, basket now empty", func(s *Service, _ *time.Time) {
			scan(s)
			s.TryBeginTenderFor(reqA, "u1")
			s.EndTender()
			s.Reset()
		}, "u1", OutcomeUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, now := trService(t)
			c.setup(s, now)
			got, sale := s.TenderOutcomeFor(reqA, c.actor)
			if got != c.want {
				t.Fatalf("outcome = %q, want %q", got, c.want)
			}
			if got == OutcomeRecovered && sale.SaleID != "s1" {
				t.Fatalf("recovered without the sale: %+v", sale)
			}
		})
	}
}

func TestTenderOutcomeFor_SpentIdRefusedAtClaim_8076(t *testing.T) {
	s, _ := trService(t)
	_, _ = s.Scan("A")
	if got, _ := s.TenderOutcomeFor(reqA, "u1"); got != OutcomeNone {
		t.Fatalf("first answer = %q", got)
	}
	if s.TryBeginTenderFor(reqA, "u1") {
		t.Fatal("a late tender carrying an id already answered none must be refused")
	}
	if s.TenderInFlight() {
		t.Fatal("a refused claim must not leave the engine in flight")
	}
	if !s.TryBeginTenderFor(reqN(2), "u1") {
		t.Fatal("a different id must still be accepted")
	}
	s.EndTender()
}

func TestTenderOutcomeFor_OtherTabInFlightDoesNotSpend_8076(t *testing.T) {
	s, _ := trService(t)
	_, _ = s.Scan("A")
	s.TryBeginTenderFor(reqN(9), "u1")
	if got, _ := s.TenderOutcomeFor(reqA, "u1"); got != OutcomePending {
		t.Fatalf("got %q", got)
	}
	s.EndTender()
	if !s.TryBeginTenderFor(reqA, "u1") {
		t.Fatal("pending must not have spent the id")
	}
	s.EndTender()
}

func TestTenderOutcomeFor_Restart_8076(t *testing.T) {
	s := newHoldService() // fresh engine: nothing known
	if got, _ := s.TenderOutcomeFor(reqA, "u1"); got != OutcomeUnknown {
		t.Fatalf("got %q", got)
	}
}

func TestTenderReqPruning_8076(t *testing.T) {
	s, now := trService(t)
	_, _ = s.Scan("A")
	s.TryBeginTenderFor(reqA, "u1")
	s.EndTender()
	*now = now.Add(tenderReqRetention + time.Minute)
	s.TryBeginTenderFor(reqN(2), "u1") // prunes
	s.EndTender()
	s.mu.Lock()
	_, kept := s.tenderReqs[reqA]
	s.mu.Unlock()
	if kept {
		t.Fatal("an ended record older than the retention must be pruned")
	}
	// cap: oldest non-running evicted first, running never evicted.
	s2, now2 := trService(t)
	for i := 0; i < tenderReqCap+10; i++ {
		*now2 = now2.Add(time.Millisecond)
		s2.TryBeginTenderFor(reqN(1000+i), "u1")
		s2.EndTender()
	}
	s2.mu.Lock()
	n := len(s2.tenderReqs)
	_, oldest := s2.tenderReqs[reqN(1000)]
	_, newest := s2.tenderReqs[reqN(1000+tenderReqCap+9)]
	s2.mu.Unlock()
	if n > tenderReqCap || oldest || !newest {
		t.Fatalf("cap: n=%d oldest kept=%v newest kept=%v", n, oldest, newest)
	}
}

func TestMarkTenderLegSent_NoRequestIsNoop_8076(t *testing.T) {
	s, _ := trService(t)
	if !s.TryBeginTender() { // kiosk / tap callers: no id
		t.Fatal("claim refused")
	}
	s.MarkTenderLegSent()
	s.BeginTenderCommit("x")
	s.EndTender()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tenderReqs) != 0 {
		t.Fatalf("an id-less tender must leave no record: %v", s.tenderReqs)
	}
}

func TestLegacyTenderOutcome_NeverNone_8076(t *testing.T) {
	states := map[string]func(s *Service){
		"empty": func(s *Service) {},
		"lines": func(s *Service) { _, _ = s.Scan("A") },
		"inflight": func(s *Service) {
			_, _ = s.Scan("A")
			s.TryBeginTender()
		},
		"recoverable": func(s *Service) {
			_, _ = s.Scan("A")
			runSale(t, s, reqA, "u1")
		},
		"refused": func(s *Service) {
			_, _ = s.Scan("A")
			s.TryBeginTenderFor(reqA, "u1")
			s.EndTender()
		},
	}
	want := map[string]TenderOutcome{"empty": OutcomeUnknown, "lines": OutcomeUnknown,
		"inflight": OutcomePending, "recoverable": OutcomeRecovered, "refused": OutcomeUnknown}
	for name, setup := range states {
		s, _ := trService(t)
		setup(s)
		got, _ := s.LegacyTenderOutcome("u1")
		if got == OutcomeNone || got != want[name] {
			t.Fatalf("%s: got %q want %q", name, got, want[name])
		}
	}
}

// The saved sale must never read `none`, whatever instant the re-read lands.
// The reader starts after the claim: before it the id is genuinely unseen.
func TestTenderOutcomeFor_SavedSaleNeverNone_Race_8076(t *testing.T) {
	for i := 0; i < 200; i++ {
		s, _ := trService(t)
		_, _ = s.Scan("A")
		id := reqN(5000 + i)
		if !s.TryBeginTenderFor(id, "u1") {
			t.Fatal("claim refused")
		}
		var wg sync.WaitGroup
		stop := make(chan struct{})
		bad := make(chan TenderOutcome, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if o, _ := s.TenderOutcomeFor(id, "u1"); o != OutcomePending && o != OutcomeRecovered {
					select {
					case bad <- o:
					default:
					}
					return
				}
			}
		}()
		s.BeginTenderCommit(s.TenderAttemptID())
		s.Reset()
		s.RecordCompletedSale(CompletedSale{SaleID: "s1", Actor: "u1"})
		s.EndTenderCommit()
		s.EndTender()
		time.Sleep(50 * time.Microsecond) // let the reader see the ended state too
		close(stop)
		wg.Wait()
		select {
		case o := <-bad:
			t.Fatalf("iteration %d: saved sale read as %q", i, o)
		default:
		}
	}
}

// M2 (review): the till never forgets an id it has answered. A spent id
// survives any number of newer ids; its late tender is still refused.
func TestTenderReqPruning_SpentIdSurvivesNewerIds_8076(t *testing.T) {
	s, now := trService(t)
	_, _ = s.Scan("A")
	if o, _ := s.TenderOutcomeFor(reqA, "u1"); o != OutcomeNone {
		t.Fatalf("first answer = %q", o)
	}
	for i := 0; i < tenderReqCap+60; i++ {
		*now = now.Add(time.Millisecond)
		if !s.TryBeginTenderFor(reqN(5000+i), "u1") {
			t.Fatalf("claim %d refused", i)
		}
		s.EndTender()
	}
	if s.TryBeginTenderFor(reqA, "u1") {
		t.Fatal("a late tender with a spent id ran after 256+ newer ids")
	}
	if o, _ := s.TenderOutcomeFor(reqA, "u1"); o != OutcomeNone {
		t.Fatalf("spent id re-read = %q, want none", o)
	}
}

// A full table with nothing evictable answers unknown and does NOT spend the
// id (it could not be kept for the retention).
func TestTenderOutcomeFor_FullTableAnswersUnknownWithoutSpending_8076(t *testing.T) {
	s, now := trService(t)
	_, _ = s.Scan("A")
	for i := 0; i < tenderReqCap; i++ {
		*now = now.Add(time.Millisecond)
		if o, _ := s.TenderOutcomeFor(reqN(7000+i), "u1"); o != OutcomeNone {
			t.Fatalf("fill %d = %q", i, o)
		}
	}
	if o, _ := s.TenderOutcomeFor(reqA, "u1"); o != OutcomeUnknown {
		t.Fatalf("full table: %q, want unknown", o)
	}
	s.mu.Lock()
	_, spent := s.tenderReqs[reqA]
	n := len(s.tenderReqs)
	s.mu.Unlock()
	if spent || n != tenderReqCap {
		t.Fatalf("id spent=%v, size %d", spent, n)
	}
	// the first tombstone is still refused at claim
	if s.TryBeginTenderFor(reqN(7000), "u1") {
		t.Fatal("first tombstone was evicted")
	}
	// the unspent id may still tender
	if !s.TryBeginTenderFor(reqA, "u1") {
		t.Fatal("an id answered unknown without spending must still be claimable")
	}
	s.EndTender()
}

// M3 (review): the real race. The claim of one id against the re-read's
// check-and-spend of the SAME id, started together. Exactly one wins: the
// tender ran (so no answer was none) or the answer was none (so the tender
// was refused).
func TestTenderOutcomeFor_ClaimVsSpendRace_8076(t *testing.T) {
	for i := 0; i < 2000; i++ {
		s, _ := trService(t)
		_, _ = s.Scan("A")
		id := reqN(20000 + i)
		var claimed bool
		var got TenderOutcome
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			if s.TryBeginTenderFor(id, "u1") {
				claimed = true
				s.MarkTenderLegSent() // a claimed tender reaches its leg
				s.EndTender()
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			got, _ = s.TenderOutcomeFor(id, "u1")
		}()
		close(start)
		wg.Wait()
		if claimed && got == OutcomeNone {
			t.Fatalf("iter %d: the tender ran AND the till said none", i)
		}
		if !claimed && got != OutcomeNone && got != OutcomePending {
			t.Fatalf("iter %d: refused tender but answer %q", i, got)
		}
	}
}

// R2-L3 (review round 2): a record whose tender reached the commit point or
// sent a leg is protected from cap eviction exactly like a spent one, so a
// flood of ended, unanswered records cannot push it out.
func TestTenderReqPruning_CommitAndLegSentSurviveCap_8076(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark func(r *tenderReq)
	}{
		{"commitReached", func(r *tenderReq) { r.commitReached = true }},
		{"legSent", func(r *tenderReq) { r.legSent = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := trService(t)
			base := s.lastSaleClock()
			s.mu.Lock()
			old := &tenderReq{actor: "u1", at: base} // the oldest record in the table
			tc.mark(old)
			s.tenderReqs = map[string]*tenderReq{reqA: old}
			for i := 0; i < tenderReqCap+50; i++ {
				s.tenderReqs[reqN(20000+i)] = &tenderReq{actor: "u1", at: base.Add(time.Second)}
			}
			s.pruneTenderReqsLocked(base, "")
			_, still := s.tenderReqs[reqA]
			n := len(s.tenderReqs)
			can := s.canSpendLocked()
			s.mu.Unlock()
			if !still {
				t.Fatalf("%s record was cap-evicted", tc.name)
			}
			if n > tenderReqCap {
				t.Fatalf("cap not enforced: %d", n)
			}
			if !can {
				t.Fatal("canSpendLocked false although evictable ended records exist")
			}
		})
	}
}
