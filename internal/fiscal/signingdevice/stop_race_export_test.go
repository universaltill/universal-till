//go:build tsecryptovision && tsesim

package signingdevice

import "context"

// HoldCard takes the card the way Stop does. finish closes the service and lets
// the card go, so whatever queued meanwhile runs right behind Stop.
func (s *Service) HoldCard() (finish func()) {
	s.sem <- struct{}{}
	return func() {
		s.cancel()
		s.closeHeld()
		s.release()
	}
}

// RefreshPastTheFirstCheck is a Refresh that passed its "started" check before
// Stop and gets the card only after it.
func (s *Service) RefreshPastTheFirstCheck(ctx context.Context) {
	if s.tryAcquire() {
		defer s.release()
		s.refreshLocked(ctx)
	}
}
