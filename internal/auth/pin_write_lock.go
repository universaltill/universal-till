package auth

import "sync"

var pinWriteMu sync.Mutex

// LockPINWrite serialises "PIN uniqueness check + PIN write" on this till
// (ADR-0115 §1 amendment 2026-12-05, ut-docs#7417). Taken on the main till
// only, by every path that stores a PIN hash. Never hold it while waiting
// on anything but the PIN write itself.
func LockPINWrite() (unlock func()) {
	pinWriteMu.Lock()
	return pinWriteMu.Unlock
}
