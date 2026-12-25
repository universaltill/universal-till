package pos

import "time"

// Lost-tender outcome (ut-docs#8076, ADR-0277). The browser mints one request
// id per tender POST (X-UT-Tender-Request) and re-sends it when it asks the
// till what became of a tender whose answer it lost. The till decides under
// ONE hold of s.mu, so no state can change between its reads.
//
// The rule every tender path must keep: the till says "did not go through"
// (OutcomeNone) only together with spending the id, so a late arrival of that
// tender is refused before anything is charged; a tender that may have
// reached a card reader or provider, or a commit point, is never "none"; and
// every ambiguous case is OutcomeUnknown ("check the Journal").

// TenderOutcome is the till's answer to a lost-tender re-read.
type TenderOutcome string

const (
	// OutcomeRecovered: the sale was saved; the receipt is returned with it.
	OutcomeRecovered TenderOutcome = "recovered"
	// OutcomeNone: nothing was saved, no card reader was asked, and the id is
	// spent so the tender cannot run late.
	OutcomeNone TenderOutcome = "none"
	// OutcomeUnknown: the till cannot say; the cashier checks the Journal.
	OutcomeUnknown TenderOutcome = "unknown"
	// OutcomePending: a tender still runs; the only non-final answer.
	OutcomePending TenderOutcome = "pending"
)

const (
	// tenderReqRetention: the client never asks after ~338 s (app.js
	// PENDING_MAX_MS plus one read), so 30 min is about 5x that. tenderReqCap bounds memory.
	tenderReqRetention = 30 * time.Minute
	tenderReqCap       = 256
)

type tenderReq struct {
	actor         string
	running       bool
	commitReached bool
	legSent       bool
	spent         bool // a tombstone: the till answered "none" for this id
	at            time.Time
}

// TenderResent reports whether a refused tender POST is a copy of one the till
// already has from actor under the same request id: running, or ended without
// the page having its answer. A spent id is not one: its page was answered.
// A FIRST tender refused because a basket edit did not finish in time
// (TryBeginTenderFor's drain) is reported too, its id is registered before that
// wait. That is safe: the page then asks what became of it, and nothing ran.
func (s *Service) TenderResent(reqID, actor string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.tenderReqs[reqID]
	return reqID != "" && r != nil && !r.spent && r.actor == actor
}

// MarkTenderLegSent records that a payment leg of the current tender is about
// to be sent to a provider or reader (it may be charged, reversed or locked).
// A no-op for a tender with no request id.
func (s *Service) MarkTenderLegSent() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.curTenderReq == "" {
		return
	}
	if r := s.tenderReqs[s.curTenderReq]; r != nil {
		r.legSent = true
	}
}

// pruneTenderReqsLocked drops ended records past the retention and, over the
// cap, the oldest ended UNANSWERED ones. A running record, a committed or
// leg-sent one, a spent id (one the
// till already answered "none" for) and keepID are never cap-evicted: a spent
// id leaves only by the retention, so a late tender with it is always refused.
func (s *Service) pruneTenderReqsLocked(now time.Time, keepID string) {
	for id, r := range s.tenderReqs {
		if !r.running && id != keepID && now.Sub(r.at) > tenderReqRetention {
			delete(s.tenderReqs, id)
		}
	}
	for len(s.tenderReqs) > tenderReqCap {
		oldestID := ""
		var oldest time.Time
		for id, r := range s.tenderReqs {
			if r.running || r.spent || r.commitReached || r.legSent || id == keepID {
				continue
			}
			if oldestID == "" || r.at.Before(oldest) {
				oldestID, oldest = id, r.at
			}
		}
		if oldestID == "" {
			return
		}
		delete(s.tenderReqs, oldestID)
	}
}

// canSpendLocked: a new tombstone fits while the table is under the cap or
// holds an evictable (ended, unanswered) record.
func (s *Service) canSpendLocked() bool {
	if len(s.tenderReqs) < tenderReqCap {
		return true
	}
	for _, r := range s.tenderReqs {
		if !r.running && !r.spent && !r.commitReached && !r.legSent {
			return true
		}
	}
	return false
}

// noneOrUnknownLocked: "did not go through" is only said for a basket that
// still holds its lines AND has no unresolved earlier payment (a locked or
// pending tender: the customer may already have been charged).
func (s *Service) noneOrUnknownLocked() TenderOutcome {
	if len(s.lines) > 0 && s.tenderLock == "" && s.pendingTender.IsZero() {
		return OutcomeNone
	}
	return OutcomeUnknown
}

// TenderOutcomeFor decides the answer for a re-read carrying reqID, asked by
// actor. It spends an id it has never seen (row 2 of ADR-0277) so a late POST
// with that id gets 409.
func (s *Service) TenderOutcomeFor(reqID, actor string) (TenderOutcome, CompletedSale) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.lastSaleClock()
	s.pruneTenderReqsLocked(now, "")
	if s.tenderInFlight { // 1
		return OutcomePending, CompletedSale{}
	}
	r := s.tenderReqs[reqID]
	if r == nil { // 2: never reached the handler, restart or pruned
		if !s.canSpendLocked() { // the tombstone could not be kept: say unknown
			return OutcomeUnknown, CompletedSale{}
		}
		if s.tenderReqs == nil {
			s.tenderReqs = map[string]*tenderReq{}
		}
		s.tenderReqs[reqID] = &tenderReq{actor: actor, spent: true, at: now}
		s.pruneTenderReqsLocked(now, reqID)
		return s.noneOrUnknownLocked(), CompletedSale{}
	}
	if r.actor != actor { // 3
		return OutcomeUnknown, CompletedSale{}
	}
	if r.spent { // 4
		return s.noneOrUnknownLocked(), CompletedSale{}
	}
	if r.commitReached { // 5, 6
		if c, ok := s.recoverableLocked(actor); ok && c.reqID == reqID {
			return OutcomeRecovered, c
		}
		return OutcomeUnknown, CompletedSale{}
	}
	if r.legSent { // 7
		return OutcomeUnknown, CompletedSale{}
	}
	return s.noneOrUnknownLocked(), CompletedSale{} // 8
}

// LegacyTenderOutcome answers a re-read with no valid request id (a stale
// cached client). It never returns OutcomeNone.
func (s *Service) LegacyTenderOutcome(actor string) (TenderOutcome, CompletedSale) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tenderInFlight {
		return OutcomePending, CompletedSale{}
	}
	if c, ok := s.recoverableLocked(actor); ok {
		return OutcomeRecovered, c
	}
	return OutcomeUnknown, CompletedSale{}
}
