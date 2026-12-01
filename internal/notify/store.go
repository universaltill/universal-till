package notify

import (
	"context"
	"time"
)

// Record is one validated local row handed to the Store.
type Record struct {
	Kind, Key, Variant       string
	Source                   Source
	Severity                 Severity
	ParamsJSON, TargetParams string
	Target                   string
	Pinned                   bool
	Permission               string
	ExpiresAt                time.Time // zero = NoExpiry
	Supersedes               bool
}

// Query scopes a read to what one viewer may see.
type Query struct {
	Now          time.Time
	Allowed      []string // required_permission must be one of these
	CloudVisible bool     // cloud_notice rows are shown (store channel / link-out rules)
	NonCounting  []string // kinds that never count in the badge
	DotKinds     []string // kinds whose unread rows set Badge.Dot
}

// Store is the persistence the Service needs; internal/data.NotificationRepo
// implements it. Every method that changes rows is atomic.
type Store interface {
	// Upsert writes one local row under lim; changed is false when an
	// identical row already existed (nothing written).
	Upsert(ctx context.Context, rec Record, lim Limits, now time.Time) (id string, changed bool, err error)
	DeleteKind(ctx context.Context, kind, key string) (int64, error)
	ListKeys(ctx context.Context, kind string) ([]string, error)
	MarkRead(ctx context.Context, id string, at time.Time) error
	Dismiss(ctx context.Context, id string, at time.Time) error
	// Undismiss clears dismissed_at only when it is not before notBefore.
	Undismiss(ctx context.Context, id string, notBefore time.Time) error
	Acknowledge(ctx context.Context, id string, at time.Time) error
	MarkAllRead(ctx context.Context, q Query, at time.Time) error
	Count(ctx context.Context, q Query) (Badge, error)
	List(ctx context.Context, q Query, tab Tab) ([]Row, error)
	// Row returns a row regardless of viewer (the service's own checks).
	Row(ctx context.Context, id string) (Row, bool, error)
	Get(ctx context.Context, q Query, id string) (Row, bool, error)
	PurgeLocal(ctx context.Context, now time.Time, retention time.Duration) (int64, error)
}
