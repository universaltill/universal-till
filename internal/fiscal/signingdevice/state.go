package signingdevice

import (
	"time"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// State is the service's cached reading of the card (design 2.6). Keys for the
// UI are "fiscal.device.state.<State>"; Warning keys are
// "fiscal.device.warn.<Warning>". "ready" never means compliant or certified:
// it only says the card answered, the time is set and the client is
// registered.
type State string

const (
	StateOff           State = "off"
	StateNoCard        State = "no_card"
	StateCardRemoved   State = "card_removed"
	StateNeedsSetup    State = "needs_setup"
	StatePinLocked     State = "pin_locked"
	StateLoggingLocked State = "logging_locked"
	StateFull          State = "full"
	StateCertExpired   State = "cert_expired"
	StateClock         State = "clock"
	StateSelfTestFail  State = "self_test_failed"
	StateIOBlocked     State = "io_blocked"
	StateInUse         State = "in_use"
	StateExportRunning State = "export_running"
	StateReady         State = "ready"
)

// Warning is a non-blocking condition shown beside a ready card.
type Warning string

const (
	WarnNearlyFull         Warning = "nearly_full"
	WarnCertExpiring       Warning = "cert_expiring"
	WarnExportStale        Warning = "export_stale"
	WarnOfflineUnconfirmed Warning = "offline_unconfirmed"
)

// Proposed thresholds (ADR-0225 Decision 5 calls them proposals).
const (
	NearlyFullFraction  = 10 // percent of the log memory still free
	CertExpiringWindow  = 60 * 24 * time.Hour
	DefaultPollInterval = 15 * time.Second
)

// Failing reports whether a state blocks the next sale before tender and so
// drives fiscal.signing_device_failing_since.<cc>. needs_setup is not failing:
// the never-configured block covers it. export_running is not failing: it is
// the Blocker's own, self-ending refusal.
func (s State) Failing() bool {
	switch s {
	case StateNoCard, StateCardRemoved, StatePinLocked, StateLoggingLocked, StateFull,
		StateCertExpired, StateClock, StateSelfTestFail, StateIOBlocked, StateInUse:
		return true
	}
	return false
}

// StateOfKind maps a driver Kind to the state it implies. ok=false means the
// kind does not change the state (a transient error such as busy or timeout).
func StateOfKind(k tse.Kind) (State, bool) {
	switch k {
	case tse.KindDeviceNotFound:
		return StateNoCard, true
	case tse.KindDisconnected, tse.KindTransportFailure, tse.KindNoStartup:
		return StateCardRemoved, true
	case tse.KindNotInitialized, tse.KindNeedsPinSetup, tse.KindClientNotRegistered:
		return StateNeedsSetup, true
	case tse.KindPinBlocked:
		return StatePinLocked, true
	case tse.KindLocked, tse.KindDisabled:
		return StateLoggingLocked, true
	case tse.KindStorageFull, tse.KindCountersExhausted:
		return StateFull, true
	case tse.KindCertificateExpired:
		return StateCertExpired, true
	case tse.KindClockNotSet, tse.KindClockImplausible:
		return StateClock, true
	case tse.KindSelfTestFailed:
		return StateSelfTestFail, true
	case tse.KindIOBlocked:
		return StateIOBlocked, true
	}
	return "", false
}

// Status is the cached, no-I/O snapshot the UI and the "status" op read. It
// never carries a path, a PIN or a vendor code.
type Status struct {
	State                      State
	Warnings                   []Warning
	Serial                     string // hex
	ClientID                   string
	StorageTotal, StorageAvail uint64
	CertEnd                    time.Time
	LastTimeSync               time.Time
	CheckedAt                  time.Time
	// Capabilities reports every unverified flag as false (ADR-0226 D3).
	CanSignOffline, SupportsUpdate bool
	Kind                           tse.Kind // last error kind, "" when none
	// MacPermission: the last open failed with EPERM on macOS, i.e. the
	// Removable Volumes consent is missing (fix key fiscal.device.fix.mac_permission).
	MacPermission bool
}
