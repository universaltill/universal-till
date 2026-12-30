// Package installgate is apart from androidupdate so that desktop builds do not
// carry the Android reports.
package installgate

import "sync/atomic"

// Gate is the till's answer to the Android shell: may the app be replaced
// now? The download takes minutes and the till sells meanwhile, so the shell asks
// right before it commits (mobile.ClaimUpdateInstall).
type Gate struct {
	Claim   func() bool   // idle; from now on no new sale starts
	Release func()        // the install did not happen
	Newest  func() string // newest known version, "" when unknown
}

// Current is nil until the till is up.
var Current atomic.Pointer[Gate]
