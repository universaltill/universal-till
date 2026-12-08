package noticeread

import (
	"context"
	"sync/atomic"
)

// pending drives the quiet status-bar item: a set-up till whose shop has no
// receipt for the current notice pair. In-memory, like enroll.NoticePending,
// so no query runs per page render.
var pending atomic.Bool

// Pending is true while a set-up till has no receipt for the current pair.
func Pending() bool { return pending.Load() }

// SetPending sets the flag (cleared on a press).
func SetPending(b bool) { pending.Store(b) }

// PublishPending sets Pending from the settings (called once at start).
func PublishPending(ctx context.Context, kv KV) {
	v, _, _ := kv.Get(ctx, "setup.completed")
	pending.Store(v == "true" && !Load(ctx, kv).HasReceipt())
}
