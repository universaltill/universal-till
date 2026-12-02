// Package tse defines the vendor-neutral hardware-TSE driver contract of
// ADR-0229 Decision 1: the Device interface (operation names of BSI TR-03153
// section 5.1), capability flags with a "verified" marker, a Kind-based
// error taxonomy, redacting PIN/PUK types and the time-sync scheduler.
//
// Nothing here says a till is compliant, certified or "TSE-ready"
// (ADR-0040). The package is not wired into the sale path: the ADR-0226
// provider adapter is the SigningProvider interface in provider.go,
// implemented by DeviceProvider and reached only through signingdevice.
package tse

import (
	"context"
	"io"
	"time"
)

// UserID is a TSE user. The cryptovision TSE has exactly these two.
type UserID string

const (
	UserAdmin     UserID = "Admin"
	UserTimeAdmin UserID = "TimeAdmin"
)

// Flag is a capability claim. Value is what the driver believes; Verified
// says it was confirmed on a real card and recorded. Anything shown to a user
// treats an unverified flag as false (ADR-0226 Decision 3): use Effective.
type Flag struct {
	Value    bool
	Verified bool
}

// Effective is Value only when Verified.
func (f Flag) Effective() bool { return f.Value && f.Verified }

// Capabilities are the no-I/O capability flags of a driver (ADR-0229
// Decision 1). A caller reads flags, never a vendor name.
type Capabilities struct {
	CanSignOffline       Flag
	NeedsInternet        Flag
	SettableClock        Flag
	ExplicitPhases       Flag
	SupportsUpdate       Flag
	DeleteAfterExport    Flag
	NeedsExclusiveAccess Flag
	RemovableMedia       Flag
	MaxClients           int
	MaxOpenTransactions  int
	ExportFormats        []string
	// MinCallGap is the wait between Close and the next Open.
	MinCallGap time.Duration
	// AuthTimeout is the automatic-logout upper bound per user. Vendor
	// sample-code comments only; verify on a developer card.
	AuthTimeout         map[UserID]time.Duration
	AuthTimeoutVerified bool
}

// AuthResult is the outcome of a successful authentication.
type AuthResult struct {
	RemainingTries int
}

// LifeCycle is the TSE life cycle state.
type LifeCycle string

const (
	LifeCycleUnknown        LifeCycle = "unknown"
	LifeCycleNotInitialized LifeCycle = "not_initialized"
	LifeCycleNoTime         LifeCycle = "no_time"
	LifeCycleActive         LifeCycle = "active"
	LifeCycleDeactivated    LifeCycle = "deactivated"
	LifeCycleDisabled       LifeCycle = "disabled"
	LifeCycleUnavailable    LifeCycle = "unavailable"
)

// Health is a cheap status read.
type Health struct {
	LifeCycle        LifeCycle
	Connected        bool
	StorageTotal     uint64
	StorageAvailable uint64
}

// Storage is the log memory in bytes.
type Storage struct {
	Total     uint64
	Available uint64
}

// SignatureCounters are the lowest, highest and next-unexported counters.
type SignatureCounters struct {
	Min, Max, NextUnexported uint64
}

// PinStates are the raw transport-state bytes of GetPinStates (order: Admin
// PIN, Admin PUK, TimeAdmin PIN, TimeAdmin PUK). The meaning of each value
// is not documented publicly: callers must not interpret them until a real
// card has been read.
type PinStates struct {
	Raw [4]byte
}

// SelfTestResult is the outcome of SelfTest.
type SelfTestResult struct {
	Completed, ErrorsFound bool
}

// TimeSyncVariant is the time format the TSE accepts.
type TimeSyncVariant string

const TimeSyncUnixTime TimeSyncVariant = "unix_time"

// UpdateVariant is which transaction updates the TSE supports.
type UpdateVariant string

const (
	UpdateSigned         UpdateVariant = "signed"
	UpdateUnsigned       UpdateVariant = "unsigned"
	UpdateSignedUnsigned UpdateVariant = "signed_and_unsigned"
)

// TransactionResult is the evidence of start/update/finish. Fields that a
// phase does not return are zero.
type TransactionResult struct {
	TransactionNumber uint64
	SignatureCounter  uint64
	LogTime           []byte
	Signature         []byte
	SerialNumber      []byte
}

// ExportFilter selects log data. A zero value selects everything.
type ExportFilter struct {
	ClientID          string
	TransactionNumber *uint64
	StartTransaction  *uint64
	EndTransaction    *uint64
	StartDate         *time.Time
	EndDate           *time.Time
	MaxRecords        *uint32
}

// Device is the vendor-neutral TSE driver (ADR-0229 Decision 1; TR-03153-1
// section 5.1 names). All errors are *Error. A Device has exactly one owner
// and serialises every call itself; callers never use it from two processes.
type Device interface {
	// Lifecycle and admin.
	Open(ctx context.Context, path string) error
	Close() error
	Initialize(ctx context.Context) error
	AuthenticateUser(ctx context.Context, user UserID, pin Secret) (AuthResult, error)
	LogOut(ctx context.Context, user UserID) error
	// InitializePuk sets the one-time PUK of a user (ADR-0229 Decision 4,
	// rule 2). It is an addition to the ADR method list.
	InitializePuk(ctx context.Context, user UserID, puk Secret) error
	GetPinStates(ctx context.Context) (PinStates, error)
	UnblockPin(ctx context.Context, user UserID, puk, newPin Secret) error
	SelfTest(ctx context.Context) (SelfTestResult, error)
	// DisableSecureElement is irreversible; decommission only.
	DisableSecureElement(ctx context.Context) error

	// Clock.
	GetTimeSyncVariant(ctx context.Context) (TimeSyncVariant, error)
	GetCurrentSeTime(ctx context.Context) (time.Time, error)
	UpdateTime(ctx context.Context, t time.Time) error

	// State.
	Capabilities() Capabilities
	Health(ctx context.Context) (Health, error)
	GetCurrentTransactionCounter(ctx context.Context) (uint64, error)
	GetCurrentLoggingSignatureCounters(ctx context.Context) (SignatureCounters, error)
	GetEndOfUsageDate(ctx context.Context) (time.Time, error)
	GetStorage(ctx context.Context) (Storage, error)

	// Clients.
	RegisterClient(ctx context.Context, clientID string) error
	DeregisterClient(ctx context.Context, clientID string) error
	GetRegisteredClients(ctx context.Context) ([]string, error)
	GetMaxNumberOfClients(ctx context.Context) (int, error)

	// Transactions.
	StartTransaction(ctx context.Context, clientID string, processData []byte, processType string, additional []byte) (TransactionResult, error)
	UpdateTransaction(ctx context.Context, txNumber uint64, clientID string, processData []byte, processType string) (TransactionResult, error)
	FinishTransaction(ctx context.Context, txNumber uint64, clientID string, processData []byte, processType string, additional []byte) (TransactionResult, error)
	GetOpenTransactions(ctx context.Context) ([]uint64, error)
	GetTransactionState(ctx context.Context, txNumber uint64) (open bool, err error)
	GetMaxNumberOfTransactions(ctx context.Context) (int, error)
	GetSupportedTransactionUpdateVariants(ctx context.Context) (UpdateVariant, error)
	LockTransactionLogging(ctx context.Context) error
	UnlockTransactionLogging(ctx context.Context) error

	// Export. Exports are TR-03151 TAR streams.
	ExportLogMessages(ctx context.Context, w io.Writer) error
	ExportFilteredTransactionLogs(ctx context.Context, w io.Writer, f ExportFilter) error
	ExportLoggingCertificates(ctx context.Context) ([]byte, error)
	ExportSerialNumbers(ctx context.Context) ([]byte, error)
	// DeleteLogMessages is owner-only and only after a verified copy.
	DeleteLogMessages(ctx context.Context) error
	DeleteLogMessagesUpTo(ctx context.Context, signatureCounter uint64) error
	GetLastTransactionLogMessage(ctx context.Context) ([]byte, error)
}
