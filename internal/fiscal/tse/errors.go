package tse

import (
	"errors"
	"fmt"
)

// Kind is the stable, vendor-neutral error taxonomy of a TSE driver
// (ADR-0229 Decision 1; names after BSI TR-03151-1 section 3.1.2 where one
// exists). A driver returns kinds and never decides what a sale does: the
// provider maps kinds to approved / unreachable / cannot-sign /
// not-this-terminal (ADR-0225 Decision 5, ADR-0227 section 5).
type Kind string

const (
	// Media and transport.
	KindDeviceNotFound   Kind = "device_not_found"
	KindDisconnected     Kind = "disconnected"
	KindTransportFailure Kind = "transport_failure"
	KindBusy             Kind = "busy"
	KindTimeout          Kind = "timeout"
	KindIOBlocked        Kind = "io_blocked"
	// State.
	KindNotInitialized     Kind = "not_initialized"
	KindNeedsPinSetup      Kind = "needs_pin_setup"
	KindClockNotSet        Kind = "clock_not_set"
	KindClockImplausible   Kind = "clock_implausible"
	KindStorageFull        Kind = "storage_full"
	KindCertificateExpired Kind = "certificate_expired"
	KindCountersExhausted  Kind = "counters_exhausted"
	KindSelfTestFailed     Kind = "self_test_failed"
	KindDisabled           Kind = "disabled"
	KindLocked             Kind = "locked"
	KindNoStartup          Kind = "no_startup"
	// Auth.
	KindNotAuthenticated Kind = "not_authenticated"
	KindNotAuthorized    Kind = "not_authorized"
	KindPinBlocked       Kind = "pin_blocked"
	KindAuthExpired      Kind = "auth_expired"
	// Request.
	KindClientNotRegistered  Kind = "client_not_registered"
	KindClientExists         Kind = "client_exists"
	KindClientLimit          Kind = "client_limit"
	KindNoTransaction        Kind = "no_transaction"
	KindOpenTransactionFound Kind = "open_transaction_found"
	KindUnexportedData       Kind = "unexported_data"
	KindParameterMismatch    Kind = "parameter_mismatch"
	KindInvalidRequest       Kind = "invalid_request"
	KindNotSupported         Kind = "not_supported"

	// Additions to the ADR-0229 list (see dev-b-notes.md, deviations).
	// KindNotImplemented marks an operation whose wire layout is not
	// confirmed from public documentation: it is stubbed, never guessed.
	KindNotImplemented Kind = "not_implemented"
	// KindDeviceError is a vendor error code that has no more specific kind.
	KindDeviceError Kind = "device_error"
	// KindSimulatorRefused is returned when a simulator is opened in a
	// release build or in a live mode.
	KindSimulatorRefused Kind = "simulator_refused"
)

// Error is the driver-level error. Code carries the vendor's raw numeric
// code for logs; Detail must never contain a PIN, PUK or token.
type Error struct {
	Kind      Kind
	Op        string
	Code      int // vendor code, 0 when none
	Retryable bool
	// RemainingTries is the PIN tries left reported by the card after a
	// failed authentication, -1 when unknown.
	RemainingTries int
	Detail         string
	Err            error
}

// ErrNotImplemented matches (errors.Is) any *Error of KindNotImplemented.
var ErrNotImplemented = errors.New("tse: operation not implemented (layout unverified)")

func (e *Error) Error() string {
	s := fmt.Sprintf("tse %s: %s", e.Op, e.Kind)
	if e.Code != 0 {
		s += fmt.Sprintf(" (code 0x%04X)", e.Code)
	}
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// Is lets errors.Is(err, ErrNotImplemented) match a KindNotImplemented error
// and errors.Is(err, &Error{Kind: k}) match by kind.
func (e *Error) Is(target error) bool {
	if target == ErrNotImplemented {
		return e.Kind == KindNotImplemented
	}
	var t *Error
	if errors.As(target, &t) && t != e {
		return t.Kind == e.Kind && t.Op == "" && t.Code == 0
	}
	return false
}

// NotImplemented builds the typed stub error: the operation exists in the
// interface but its byte layout is not confirmed (ADR-0229: never guess).
func NotImplemented(op, why string) *Error {
	return &Error{Kind: KindNotImplemented, Op: op, Detail: "unverified: " + why, RemainingTries: -1}
}

// KindOf returns the Kind of err, or "" if err is not a *Error.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// FailClosed reports whether a kind means the card is unusable for the next
// sale (ADR-0229 Decision 5: missing, removed, unreadable, full, expired,
// clock-bad, self-test failed, PIN blocked, disabled).
func FailClosed(k Kind) bool {
	switch k {
	case KindDeviceNotFound, KindDisconnected, KindTransportFailure, KindIOBlocked,
		KindStorageFull, KindCertificateExpired, KindClockImplausible, KindSelfTestFailed,
		KindPinBlocked, KindDisabled, KindNoStartup, KindNotInitialized, KindClockNotSet,
		KindCountersExhausted:
		return true
	}
	return false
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
