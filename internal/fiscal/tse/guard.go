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

// RefuseSimulator is the guard every simulator constructor calls (ADR-0229
// Decision 6): a simulated TSE is refused in a release build and in any
// German live mode, whatever a setting says. liveMode is REQUIRED: a nil
// check is refused (fail closed), it is not "not live". It must report true
// while fiscal.system_of_record is true or any German live mode is on; the
// registered SetLiveProbe is asked as well and either one saying live refuses.
//
// The simulator's signatures are never fiscal signatures.
func RefuseSimulator(liveMode func() bool) error {
	refuse := func(why string) error {
		return &Error{Kind: KindSimulatorRefused, Op: "simulator", RemainingTries: -1, Detail: why}
	}
	switch {
	case ReleaseBuild:
		return refuse("release build")
	case liveMode == nil:
		return refuse("no live-mode check supplied")
	case liveMode():
		return refuse("live fiscal mode")
	}
	if p := liveProbe.Load(); p != nil && (*p)() {
		return refuse("live fiscal mode (till probe)")
	}
	return nil
}
