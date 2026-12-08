package auth

import (
	"context"
	"sync"
)

// pinWriteCh is a one-slot channel lock (not a sync.Mutex) so a waiter can
// give up when its ctx ends (ut-docs#7417 review M2).
var pinWriteCh = make(chan struct{}, 1)

// LockPINWriteCtx serialises "PIN uniqueness check + PIN write" on this till
// (ADR-0115 §1 amendment 2026-12-05, ut-docs#7417). Taken on the main till
// only, by every path that stores a PIN hash. Never hold it while waiting
// on anything but the PIN write itself. It returns ctx.Err() instead of
// waiting once ctx is done; a done ctx never takes the lock, even a free
// one. The returned unlock is safe to call more than once (use it with defer).
func LockPINWriteCtx(ctx context.Context) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case pinWriteCh <- struct{}{}:
		return onceUnlock(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func onceUnlock() func() {
	var once sync.Once
	return func() { once.Do(func() { <-pinWriteCh }) }
}
