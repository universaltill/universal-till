package cloudsync

import "time"

// reset clears a class's scheduling state between tests.
func (c *heldClass) reset() { c.lastNS.Store(0); c.pausedTo.Store(0) }

// paused reports whether the class is resting after a pause.
func (c *heldClass) paused(now time.Time) bool { return now.UnixNano() < c.pausedTo.Load() }
