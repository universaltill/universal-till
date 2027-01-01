//go:build tsecryptovision && tsesim

package signingdevice

import "context"

// HoldCard takes the card like a sale in flight and returns its release.
func (s *Service) HoldCard() func() {
	s.sem <- struct{}{}
	return s.release
}

// RefreshPastTheFirstCheck is a Refresh that passed its "started" check before
// Stop and gets the card only after it.
func (s *Service) RefreshPastTheFirstCheck(ctx context.Context) {
	if s.tryAcquire() {
		defer s.release()
		s.refreshLocked(ctx)
	}
}
