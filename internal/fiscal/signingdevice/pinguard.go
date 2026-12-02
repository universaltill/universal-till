package signingdevice

import (
	"errors"
	"sync"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// ErrNeedsSure: two wrong PINs are recorded for this user; the UI must get an
// explicit "I am sure" before a third try (design 2.2, ADR-0229 D4 rule 5).
var ErrNeedsSure = errors.New("signingdevice: third PIN try needs explicit confirmation")

// PinGuard counts wrong PIN attempts per card user. The counts are
// persistent, non-secret (fiscal.signing_device.pin_failures.<user>).
type PinGuard struct {
	mu  sync.Mutex
	Get func(user tse.UserID) int
	Set func(user tse.UserID, n int)
}

// Check refuses a third try unless sure.
func (g *PinGuard) Check(user tse.UserID, sure bool) error {
	if g == nil || g.Get == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Get(user) >= 2 && !sure {
		return ErrNeedsSure
	}
	return nil
}

// Note records the outcome of an authentication: a wrong PIN counts, a
// success resets. Other errors change nothing.
func (g *PinGuard) Note(user tse.UserID, err error) {
	if g == nil || g.Get == nil || g.Set == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case err == nil:
		if g.Get(user) != 0 {
			g.Set(user, 0)
		}
	case tse.KindOf(err) == tse.KindNotAuthenticated:
		g.Set(user, g.Get(user)+1)
	}
}
