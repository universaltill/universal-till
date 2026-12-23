package pos

import "time"

// LastSaleTTL bounds how long a lost tender's receipt can be recovered
// (ut-docs#6925): it covers the client's 40x1.5 s re-read loop plus slow
// readers, and is well under any shift.
const LastSaleTTL = 5 * time.Minute

// CompletedSale is the cashier's last completed sale, kept so a client that
// lost the tender's response can still show its receipt (ut-docs#6925). In
// memory only; never set on the kiosk engine (ADR-0020).
type CompletedSale struct {
	SaleID    string
	ReceiptNo string
	// Actor is the session user id of the cashier who took the sale ("" on a
	// no-auth till).
	Actor string
	// ViewHTML is the exact #basket inner HTML the tender response carried.
	ViewHTML string
	At       time.Time
	gen      uint64 // recomputeGen when recorded
	reqID    string // client tender request id (ut-docs#8076)
}

func (s *Service) lastSaleClock() time.Time {
	if s.lastSaleNow != nil {
		return s.lastSaleNow()
	}
	return time.Now()
}

// RecordCompletedSale remembers the sale the cashier tender just committed.
// Call it before the tender request releases its claim, so the recorded
// generation is the post-reset one.
func (s *Service) RecordCompletedSale(c CompletedSale) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.At = s.lastSaleClock()
	c.gen = s.recomputeGen
	c.reqID = s.curTenderReq
	s.lastSale = &c
}

// RecoverCompletedSale returns the last completed sale when it is still the
// state of the till: no tender running, no basket change since, within
// LastSaleTTL and recorded by the same actor. It is not consumed.
func (s *Service) RecoverCompletedSale(actor string) (CompletedSale, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recoverableLocked(actor)
}

// recoverableLocked is RecoverCompletedSale's decision; the caller holds mu.
func (s *Service) recoverableLocked(actor string) (CompletedSale, bool) {
	c := s.lastSale
	if c == nil || s.tenderInFlight {
		return CompletedSale{}, false
	}
	if s.lastSaleClock().Sub(c.At) > LastSaleTTL {
		s.lastSale = nil
		return CompletedSale{}, false
	}
	if c.gen != s.recomputeGen || len(s.lines) != 0 || s.customerID != "" {
		return CompletedSale{}, false
	}
	if c.Actor != actor {
		return CompletedSale{}, false
	}
	return *c, true
}
