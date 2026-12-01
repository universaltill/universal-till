// Package notify is the till's notification centre API (ADR-0193,
// ut-docs#6384): the kind registry, the bounds, the safe-target registry and
// the Service producers raise through. It is pure: no SQL, no net/http, no
// file I/O. Storage is the Store interface (internal/data implements it).
//
// Offline-first: every raise is a local write. Nothing here calls the
// network, and nothing on the sale path waits on it.
package notify

import (
	"context"
	"errors"
	"time"
)

// Severity uses the same strings as internal/cloudnotice.
type Severity string

// Severities, lowest first.
const (
	SevInfo      Severity = "info"
	SevImportant Severity = "important"
	SevCritical  Severity = "critical"
)

func (s Severity) rank() int {
	switch s {
	case SevInfo:
		return 0
	case SevImportant:
		return 1
	case SevCritical:
		return 2
	}
	return -1
}

// Source says who produced a row.
type Source string

// Sources (migration 139).
const (
	SourceSystem      Source = "system"
	SourceUpdate      Source = "update"
	SourceFeedback    Source = "feedback"
	SourceCloudOffer  Source = "cloud_offer"
	SourceCloudNotice Source = "cloud_notice"
	SourcePlugin      Source = "plugin"
)

// Item is what a producer raises.
type Item struct {
	Kind         string            // a registered kind constant, e.g. KindUpdateAvailable
	Key          string            // dedupe key, 1..64 bytes of [0-9A-Za-z._:-]
	Variant      string            // msg_key suffix; must be in Kind.Variants ("" = the first one)
	Params       map[string]string // strings only; JSON <= MaxParamsBytes
	Target       string            // optional override; must be in Kind.Targets ("" = Kind.Targets[0])
	TargetParams map[string]string
	Severity     Severity // "" = Kind.Severity; never above Kind.MaxSeverity
	Pinned       bool     // only if Kind.Pinnable
}

// CloudText is the sender-supplied text of a cloud_notice row.
type CloudText struct {
	Title, Body, LinkJSON, SenderKind, SenderName string
	Rev                                           int
}

// Row is what the UI renders.
type Row struct {
	ID, Kind, Key, Variant string
	Source                 Source
	Severity               Severity
	Params, TargetParams   map[string]string
	Target                 string
	Pinned                 bool
	RequiredPermission     string
	CreatedAt, ExpiresAt   time.Time
	ReadAt, DismissedAt    *time.Time
	AckedAt                *time.Time
	Cloud                  *CloudText // non-nil only for source cloud_notice
}

// Unread: not opened and not dismissed.
func (r Row) Unread() bool { return r.ReadAt == nil && r.DismissedAt == nil }

// Tab selects the list.
type Tab int

// Tabs. Inbox: not dismissed (unread and read). Archive: dismissed.
const (
	Inbox Tab = iota
	Archive
)

// Viewer is the set of actions the current operator holds among Permissions().
type Viewer struct{ Allowed []string }

// Badge is the bell's state.
type Badge struct {
	Unread   int
	Critical bool
	Dot      bool
}

// Notifier is the API producers and the UI use.
type Notifier interface {
	Raise(ctx context.Context, it Item) (id string, err error)
	Resolve(ctx context.Context, kind, key string) error // key "" = every row of the kind
	MarkRead(ctx context.Context, id string) error
	Dismiss(ctx context.Context, id string) error   // ErrNotDismissible for pinned/critical/!Dismissible
	Undismiss(ctx context.Context, id string) error // only within UndoServerWindow of dismissed_at
	Acknowledge(ctx context.Context, id string) error
	MarkAllRead(ctx context.Context, v Viewer) error // never dismisses, never touches pinned
	Count(ctx context.Context, v Viewer) (Badge, error)
	List(ctx context.Context, v Viewer, tab Tab) ([]Row, error)
	Get(ctx context.Context, v Viewer, id string) (Row, bool, error)
}

// Errors.
var (
	ErrUnknownKind    = errors.New("notify: unknown kind")
	ErrBadItem        = errors.New("notify: invalid item")
	ErrFull           = errors.New("notify: store full of unread critical or pinned rows")
	ErrNotDismissible = errors.New("notify: this notification cannot be dismissed")
	ErrBelowFloor     = errors.New("notify: available memory below the floor")
	ErrProducerCap    = errors.New("notify: this source already holds its maximum of unread critical or pinned rows")
)
