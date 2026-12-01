package notify

import "time"

// Bounds (ADR-0193 decision 4, ADR-0176 §3, §12). The store is a bounded
// cache of local state, never an archive.
const (
	MaxRows        = 100
	MaxBytes       = 256 << 10
	MaxPerSource   = 10 // local sources; cloud rows are bounded by ADR-0176's 20 per pull
	MaxParamsBytes = 512
	MemFloorBytes  = 64 << 20 // same figure as the sell-screen cache's floor
	LocalRetention = 90 * 24 * time.Hour
	// UndoWindow is what the client's undo bar shows; the server accepts an
	// undo for UndoServerWindow (clock skew and a slow tap).
	UndoWindow       = 8 * time.Second
	UndoServerWindow = 30 * time.Second
	// NoExpiry is stored as expires_at of a local row without a TTL.
	NoExpiry = "9999-12-31T00:00:00.000000Z"
	// memCheckEvery caps how often the memory probe runs.
	memCheckEvery = 30 * time.Second
)

// Limits are the caps a store enforces on a write.
type Limits struct{ MaxRows, MaxBytes, MaxPerSource int }

// DefaultLimits are the production caps.
func DefaultLimits() Limits {
	return Limits{MaxRows: MaxRows, MaxBytes: MaxBytes, MaxPerSource: MaxPerSource}
}
