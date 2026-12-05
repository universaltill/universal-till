package auth

import "context"

// LockPINWrite blocks until the PIN-write lock is free (tests only; production
// paths use LockPINWriteCtx).
func LockPINWrite() (unlock func()) {
	u, _ := LockPINWriteCtx(context.Background())
	return u
}
