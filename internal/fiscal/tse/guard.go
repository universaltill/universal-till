package tse

import "sync/atomic"

// liveProbe is the till's own reading of "German live mode" (the fiscal wiring
// registers it: fiscal.system_of_record or any live mode). RefuseSimulator
// consults it in addition to the caller's check, so a caller that passes
// "not live" cannot open a simulator while the till itself is live.
var liveProbe atomic.Pointer[func() bool]

// SetLiveProbe registers the till's live-mode reading (nil clears it).
func SetLiveProbe(f func() bool) {
	if f == nil {
		liveProbe.Store(nil)
		return
	}
	liveProbe.Store(&f)
}
