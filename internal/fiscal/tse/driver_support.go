//go:build tsecryptovision || tsesim

package tse

// Helpers only a hardware or simulator driver build uses. They live behind
// the driver tags so the default (untagged) build carries no code that only
// a driver can reach (deadcode baseline, ut-docs#1581).

// NotImplemented builds the typed stub error: the operation exists in the
// interface but its byte layout is not confirmed (ADR-0229: never guess).
func NotImplemented(op, why string) *Error {
	return &Error{Kind: KindNotImplemented, Op: op, Detail: "unverified: " + why, RemainingTries: -1}
}

// FromTransportCode maps a Transport Layer error code (0x8000..0x801F and
// 0x40xx) to a Kind, from the vendor's public "Error Codes" table. The
// mapping of codes that TR-03151 defines is by name; the rest is our
// judgement and is recorded in dev-b-notes.md.
func FromTransportCode(code int) Kind {
	if code>>8 == 0x40 {
		return KindTransportFailure // SD card controller error, LSB = detail
	}
	switch code {
	case 0x8000, 0x8002, 0x801C:
		return KindTransportFailure
	case 0x8001, 0x800B, 0x8013, 0x8014, 0x8015, 0x8016:
		return KindInvalidRequest
	case 0x8005, 0x801E:
		return KindStorageFull
	case 0x8006, 0x801B:
		return KindDisabled
	case 0x8007:
		return KindNotAuthorized
	case 0x8008:
		return KindNotAuthenticated
	case 0x8009:
		return KindNotInitialized
	case 0x800D:
		return KindCertificateExpired
	case 0x800E, 0x801A:
		return KindNoTransaction
	case 0x8011:
		return KindClockNotSet
	case 0x8012, 0x8019:
		return KindClientNotRegistered
	case 0x8017:
		return KindUnexportedData
	case 0x8018:
		return KindParameterMismatch
	case 0x801D:
		return KindNoStartup
	case 0x801F:
		return KindSelfTestFailed
	case 0x8003, 0x8004, 0x800A, 0x800C, 0x800F, 0x8010:
		return KindDeviceError
	}
	return KindDeviceError
}

// NewTransportError builds the *Error for a Transport Layer code.
func NewTransportError(op string, code int) *Error {
	k := FromTransportCode(code)
	return &Error{Kind: k, Op: op, Code: code, RemainingTries: -1,
		Retryable: k == KindBusy || k == KindTimeout}
}

// LiveProbeSet reports whether the till registered its live-mode reading. A
// simulator driver registration refuses to build without one (fail closed).
func LiveProbeSet() bool { return liveProbe.Load() != nil }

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
